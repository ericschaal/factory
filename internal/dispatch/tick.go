package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// observed is what observeAndDecide gathered for the merge line and run starts.
type observed struct {
	cands      []pipeline.Candidate
	views      map[string]pipeline.View
	merge      []pipeline.View
	unobserved []string // stage:merge beads whose view failed: they hold the line
}

// tickRepo is one pass over one repo: recover, drop, observe, decide, act,
// start, close finished epics, clean up after closed beads.
func (d *Dispatcher) tickRepo(ctx context.Context, r *Repo, ctrl *config.Control) {
	notClosed, err := r.BD.List(ctx, "", "")
	if err != nil {
		d.logf("%s: bd unavailable, skipping this tick: %v", r.Name, err)
		return
	}
	for id := range r.pendingCleanup {
		d.reconcileClosed(ctx, r, id, nil)
	}
	inProgress := pipeline.WithStatus(notClosed, beads.StatusInProgress)
	d.heartbeat(ctx, r)
	if d.recover(ctx, r, inProgress) {
		// A recovered limit applies to this repo and every repo left in the tick.
		*ctrl = d.loadControl()
		// A bead whose lost run was reaped may be droppable now.
		if fresh, err := r.BD.List(ctx, "", ""); err == nil {
			notClosed = fresh
		} else {
			d.logf("%s: bd list after recovery: %v", r.Name, err)
		}
	}
	dropping := d.dropRequested(ctx, r, pipeline.DropRequests(notClosed))
	d.recoverPlanEdits(ctx, r, notClosed)
	d.noticeNewBeads(r, notClosed)

	d.relevel(ctx, r, notClosed)
	d.autoQueue(ctx, r, notClosed)

	// Recovery, drops and places may have moved beads since: list the ones
	// the steps below work on again.
	pending, err := r.BD.List(ctx, "open,blocked", "")
	if err != nil {
		d.logf("%s: bd list: %v", r.Name, err)
		return
	}
	open, blocked := pipeline.WithStatus(pending, beads.StatusOpen), pipeline.WithStatus(pending, beads.StatusBlocked)
	fetchErr := r.fetch(ctx)
	fetched := fetchErr == nil
	if !fetched {
		d.logf("%s: git fetch failed; PR checks and new runs wait for the next tick: %v", r.Name, fetchErr)
	}

	// Work reservations: a live run's, and those with a PR in flight, including
	// beads waiting on the lead or held by hand. A bead dropped earlier in
	// this tick may keep its area busy until the next tick.
	busy := pipeline.BusyWork(slices.Concat(inProgress, blocked, open))
	for _, lr := range d.liveIn(r) {
		pipeline.HoldWork(busy, lr.bead)
	}
	// From here on a bead the lead asked to drop is the drop step's alone:
	// the steps below get open and blocked without it. Reservations above and
	// the leftover cleanup at the end still count it: its PR and workspace
	// are there until the drop closes it.
	queued, waiting := pipeline.Undropped(open), pipeline.Undropped(blocked)
	p := d.policy(r)
	obs := d.observeAndDecide(ctx, r, ctrl, queued, fetched, p)
	acts := pipeline.MergeLine(obs.merge, obs.unobserved, p, d.Now())
	// Without a fetch the merge beads were not observed: the last snapshot
	// stands, and ages, until a tick can see the line again.
	if fetched {
		if err := saveLine(r.Path, pipeline.SnapshotLine(obs.merge, obs.unobserved, acts, p, d.Now())); err != nil {
			d.logf("%s: save the merge line: %v", r.Name, err)
		}
	}
	for id, a := range acts {
		if v, ok := obs.views[id]; ok {
			d.act(ctx, r, v, a)
		}
	}
	for _, v := range pipeline.Stuck(obs.merge, p, d.Now()) {
		day := d.Now().Format("2006-01-02")
		d.recordBeadEventOnce(r, events.Event{
			Bead: v.Bead.ID, Title: v.Bead.Title, Event: events.MergeStuck,
			Detail: "waiting since " + v.Approval.Since.Local().Format("Jan 2 15:04") + " (" + day + ")", Link: v.PR.URL,
		})
	}
	due := d.refineDue(ctx, r, ctrl, fetched)
	var took pipeline.SlotTurn
	if fetched {
		d.closeOutWaiting(ctx, r, waiting)
		if err := d.resolveWorkspace(ctx, r); err != nil {
			d.logf("%s: new runs waiting for a workspace: %v", r.Name, err)
		} else {
			took = d.startRuns(ctx, r, ctrl, obs.cands, obs.views, busy, due)
		}
	}
	d.closeDoneEpics(ctx, r, queued)
	d.cleanLeftovers(ctx, r, slices.Concat(inProgress, dropping, blocked, open))
	d.maybeReplan(ctx, r, ctrl)
	d.maybeRefine(ctx, r, due, took)
	d.maybeAudit(ctx, r, ctrl, fetched)
}

// observeAndDecide observes the repo's default branch and queued beads, acts
// on non-merge decisions, updates unobservedLast, and returns the candidates
// and merge-line inputs for the rest of the tick.
func (d *Dispatcher) observeAndDecide(ctx context.Context, r *Repo, ctrl *config.Control, queued []beads.Bead, fetched bool, p pipeline.Policy) observed {
	mainCI, mainAge := d.observeMain(ctx, r)
	paused := pipeline.InForce(ctrl.Limits, d.Now())
	starts := d.lastStarts()
	obs := observed{views: map[string]pipeline.View{}}
	logs := make(map[string]string)
	unobservedBefore := d.unobservedLast[r.Name]
	for i := range queued {
		b := &queued[i]
		observe, needsGitHub := pipeline.ObserveQueued(b, fetched)
		if !observe {
			continue
		}
		stage := b.Stage()
		v, err := d.observe(ctx, r, b, needsGitHub)
		if v.Bead != nil { // the state was read; filing needs nothing else
			v.State, _ = d.fileFound(ctx, r, v)
		}
		if err != nil {
			d.logf("%s %s: observe: %v", r.Name, b.ID, err)
			switch {
			case stage == beads.StageMerge:
				obs.unobserved = append(obs.unobserved, b.ID)
				if pipeline.MergeHeldNotice(err, slices.Contains(unobservedBefore, b.ID)) {
					d.mergeHeld(ctx, r, b, err)
				}
			case errors.Is(err, pipeline.ErrStateUnreadable):
				d.unreadable(ctx, r, b, err)
			}
			continue
		}
		v.Main, v.MainAge = mainCI, mainAge
		if c, ok := pipeline.CheckToInspect(v, p); ok {
			v.FailedLog = d.failedLog(ctx, r, c)
			if strings.Contains(c.Link(), "/job/") && v.FailedLog != "" {
				logs[c.Link()] = v.FailedLog
			}
		}
		v.Paused, v.LastStart = paused, starts
		d.waitingApproval(ctx, r, v)
		if stage == beads.StageMerge {
			obs.merge = append(obs.merge, v)
			obs.views[b.ID] = v
			continue
		}
		switch a := pipeline.Decide(v, p).(type) {
		case pipeline.Start:
			obs.cands = append(obs.cands, pipeline.Candidate{Bead: b, Start: a})
			obs.views[b.ID] = v
		default:
			d.act(ctx, r, v, a)
		}
		if pipeline.NoChecks(v, d.Now()) {
			d.noChecks(ctx, r, v)
		}
	}
	r.failedLogs = logs
	d.unobservedLast[r.Name] = obs.unobserved
	return obs
}

// lastStarts is when each model last started a build or review run:
// lastStartsOf(events.RunStarted).
func (d *Dispatcher) lastStarts() map[string]time.Time {
	return d.lastStartsOf(events.RunStarted)
}

// lastStartsOf is when each model last logged the start event start, in any
// repo's event log: a provider's usage is shared by every repo.
func (d *Dispatcher) lastStartsOf(start string) map[string]time.Time {
	out := map[string]time.Time{}
	for _, r := range d.Repos {
		for m, t := range r.Log.LastStarts(start) {
			if t.After(out[m]) {
				out[m] = t
			}
		}
	}
	return out
}

// startRuns starts what pipeline.PickStarts picks, unless the factory is
// paused, and returns who took a slot the due refinement round (due) and a
// build both wanted. A candidate whose provider is at its
// usage limit waits. Each start is decided again from its view with the
// starts made since, so the runs started in one tick spread over a stage's
// models too.
func (d *Dispatcher) startRuns(ctx context.Context, r *Repo, ctrl *config.Control, cands []pipeline.Candidate, views map[string]pipeline.View, busy map[string]string, due *dueRound) pipeline.SlotTurn {
	if ctrl.Paused || len(cands) == 0 {
		return ""
	}
	ready, err := r.BD.Ready(ctx, []string{beads.StageImplement, beads.StageChanges, beads.StageReview})
	if err != nil {
		d.logf("%s: bd ready: %v", r.Name, err)
		return ""
	}
	isReady := map[string]bool{}
	for _, b := range ready {
		isReady[b.ID] = true
	}
	w := pipeline.Tick{Candidates: cands, Ready: isReady, Held: busy, Slots: d.freeSlots(r), Paths: d.Global().PathScheduling}
	if due != nil {
		w.RefineDue, w.RefineRoom, w.LastTurn = true, due.room, due.turn
	}
	starts := pipeline.PickStarts(w)
	for _, o := range starts.Overlaps {
		d.recordBeadEventOnce(r, events.Event{Bead: o.Bead.ID, Title: o.Bead.Title,
			Event: events.PathOverlap, Detail: fmt.Sprintf("%s held by %s", o.Resource, o.Holder)})
	}
	p := d.policy(r)
	for _, c := range starts.Picks {
		// The view's state, not the listed bead's: this tick may have
		// written it since (fileFound).
		v := views[c.Bead.ID]
		v.LastStart = d.lastStarts()
		start, ok := pipeline.Decide(v, p).(pipeline.Start)
		if !ok {
			continue
		}
		d.startRun(ctx, r, c.Bead, start, v.State)
	}
	return starts.Turn.Settle(d.hasFreeSlot(r))
}
