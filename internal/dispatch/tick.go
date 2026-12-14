package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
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
	fetched := r.fetch(ctx) == nil
	if !fetched {
		d.logf("%s: git fetch failed; PR checks and new runs wait for the next tick", r.Name)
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
		_, _ = r.Log.Once(events.Event{Bead: v.Bead.ID, Title: v.Bead.Title, Event: events.MergeStuck, Detail: "waiting since " + v.Approval.Since.Local().Format("Jan 2 15:04") + " (" + day + ")", Link: v.PR.URL})
	}
	due := d.refineDue(ctx, r, ctrl, fetched)
	var took pipeline.SlotTurn
	if fetched {
		d.closeOutWaiting(ctx, r, waiting)
		took = d.startRuns(ctx, r, ctrl, obs.cands, obs.views, busy, due)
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
		stage := b.Stage()
		if !pipeline.Dispatchable(b) || b.Has(beads.NeedsHuman) {
			continue
		}
		needsGitHub := stage != beads.StageImplement
		if needsGitHub && !fetched {
			continue
		}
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

// closeDoneEpics closes each epic in open whose children are all closed now
// (pipeline.EpicDone), merged or dropped, this tick or earlier. It runs after
// the merges, so an epic closes in the tick its last child merges; one whose
// close failed is tried again next tick.
func (d *Dispatcher) closeDoneEpics(ctx context.Context, r *Repo, open []beads.Bead) {
	for i := range open {
		e := &open[i]
		if e.Type != "epic" {
			continue
		}
		kids, err := r.BD.Children(ctx, e.ID)
		if err != nil {
			d.logf("%s %s: epic children: %v", r.Name, e.ID, err)
			continue
		}
		if !pipeline.EpicDone(e, kids) {
			continue
		}
		if err := d.closeBead(ctx, r, e.ID, actorDispatcher, pipeline.EpicReason); err != nil {
			d.logf("%s %s: close epic: %v", r.Name, e.ID, err)
			continue
		}
		_ = r.Log.Add(events.Event{Bead: e.ID, Title: e.Title, Event: events.BeadClosed, Detail: "epic complete"})
	}
}

// cleanLeftovers removes the workspace of each closed bead that still has
// one (pipeline.LeftoverWorkspaces), and the branches of each closed bead
// whose local bead/<id> branch is still there (pipeline.LeftoverBranches):
// the cleanup on drop or merge failed. listed are the beads this tick listed
// as not closed; any other bead with a workspace or branch is looked up. One
// that fails again is logged and tried next tick.
func (d *Dispatcher) cleanLeftovers(ctx context.Context, r *Repo, listed []beads.Bead) {
	branches, err := r.Git.BeadBranches(ctx)
	if err != nil {
		d.logf("%s: list bead branches: %v", r.Name, err)
		return
	}
	status := map[string]string{}
	for _, b := range listed {
		status[b.ID] = b.Status
	}
	lookUp := func(id string) {
		if _, ok := status[id]; ok {
			return
		}
		if b, err := r.BD.Show(ctx, id); err == nil {
			status[id] = b.Status
		}
	}
	for _, br := range branches {
		if id, ok := strings.CutPrefix(br, "bead/"); ok {
			lookUp(id)
		}
	}
	for _, id := range pipeline.LeftoverBranches(branches, status) {
		d.removeLeftover(ctx, r, id, "bead/"+id)
	}
	for _, id := range d.leftoverWorkspaces(ctx, r, status, lookUp) {
		if err := d.removeBeadWorkspace(ctx, r, id); err != nil {
			d.logf("%s %s: cleanup of a closed bead's workspace, trying again next tick: %v", r.Name, id, err)
			continue
		}
		d.logf("%s %s: removed the closed bead's workspace", r.Name, id)
	}
}

// removeLeftover removes a closed bead's workspace and branches, logging a
// failure for the next tick to retry.
func (d *Dispatcher) removeLeftover(ctx context.Context, r *Repo, id, branch string) {
	if err := d.removeBead(ctx, r, id, branch); err != nil {
		d.logf("%s %s: cleanup of a closed bead, trying again next tick: %v", r.Name, id, err)
		return
	}
	d.logf("%s %s: removed the closed bead's workspace and branch %s", r.Name, id, branch)
}

// unreadable tells the lead, once, that a bead's stored state cannot be
// read: the dispatcher leaves the bead alone until it is fixed.
func (d *Dispatcher) unreadable(ctx context.Context, r *Repo, b *beads.Bead, err error) {
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.StateUnreadable, Detail: oneLine(err.Error(), 160)},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title,
			Line: "Its saved progress cannot be read, so the factory leaves it alone.",
			Body: []string{fmt.Sprintf("To start it over: bd update %s --unset-metadata %s", b.ID, beads.MetaKey)}})
}

// mergeHeld tells the lead, once per distinct error, that a stage:merge bead
// could not be observed and so holds the repo's merge line
// (pipeline.MergeLine). It stands in for unreadable on such a bead, so the
// lead gets one notice, with the way to start the bead over when its state
// is what cannot be read.
func (d *Dispatcher) mergeHeld(ctx context.Context, r *Repo, b *beads.Bead, err error) {
	detail := oneLine(err.Error(), 160)
	fix := "Fix the cause, or drop it: factory drop " + b.ID
	if errors.Is(err, pipeline.ErrStateUnreadable) {
		fix = fmt.Sprintf("To start it over: bd update %s --unset-metadata %s, or drop it: factory drop %s", b.ID, beads.MetaKey, b.ID)
	}
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.MergeHeld, Detail: detail},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title,
			Line: fmt.Sprintf("It cannot be observed, so no PR in %s merges until it is fixed: %s", r.Name, detail),
			Body: []string{fix}})
}

// closeOutWaiting closes out a blocked bead, waiting on the lead or held by
// them after Take it over, whose PR was merged or closed on GitHub meanwhile,
// as pipeline.WaitingPR decides.
func (d *Dispatcher) closeOutWaiting(ctx context.Context, r *Repo, blocked []beads.Bead) {
	for i := range blocked {
		b := &blocked[i]
		if s := b.Stage(); s == "" || s == beads.StageImplement {
			continue
		}
		s, err := r.state(ctx, b)
		if err != nil || s.PR == "" {
			continue
		}
		pr, err := r.GH.PR(ctx, s.PR)
		if err != nil {
			continue
		}
		if a := pipeline.WaitingPR(pr); a != nil {
			d.act(ctx, r, pipeline.View{Bead: b, State: s, PR: pr}, a)
		}
	}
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

// startRuns starts what Schedule picks, unless the factory is paused, sharing
// the free slots with a due refinement round (due) by TakeTurns, and
// returns who took a slot both wanted. A candidate whose provider is at its
// usage limit waits. Each start is decided again from its view with the
// starts made since, so the runs started in one tick spread over a stage's
// models too.
func (d *Dispatcher) startRuns(ctx context.Context, r *Repo, ctrl *config.Control, cands []pipeline.Candidate, views map[string]pipeline.View, busy map[string]string, due *dueRound) pipeline.SlotTurn {
	if ctrl.Paused || len(cands) == 0 {
		return ""
	}
	ready, err := r.BD.Ready(ctx, []string{beads.StageImplement, beads.StageChanges, beads.StageReview})
	if err != nil {
		return ""
	}
	isReady := map[string]bool{}
	for _, b := range ready {
		isReady[b.ID] = true
	}
	var ok []pipeline.Candidate
	for _, c := range cands {
		if isReady[c.Bead.ID] { // dependencies met
			ok = append(ok, c)
		}
	}
	slots := d.freeSlots(r)
	p := d.policy(r)
	free, refine, room := min(slots.Global, slots.Repo), due != nil, due != nil && due.room
	turn := d.lastRefine(r).Turn
	picks, took := pipeline.TakeTurns(pipeline.Schedule(ok, busy, slots), free, refine, room, turn)
	pathPicks, waits := pipeline.SchedulePaths(ok, busy, slots)
	for _, c := range picks {
		if w, exists := waits[c.Bead.ID]; exists {
			_, _ = r.Log.Once(events.Event{Bead: c.Bead.ID, Title: c.Bead.Title,
				Event: events.PathOverlap, Detail: fmt.Sprintf("%s held by %s", w.Resource, w.Holder)})
		}
	}
	if d.Global().PathScheduling {
		picks, took = pipeline.TakeTurns(pathPicks, free, refine, room, turn)
	}
	for _, c := range picks {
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
	return took
}

// act carries out one decision. Every action can be repeated safely: a tick
// that dies halfway is finished by the next one.
func (d *Dispatcher) act(ctx context.Context, r *Repo, v pipeline.View, a pipeline.Action) {
	b := v.Bead
	ev := events.Event{Bead: b.ID, Title: b.Title}
	if v.PR != nil {
		ev.Link = v.PR.URL
	}
	switch a := a.(type) {
	case pipeline.Wait:
	case pipeline.Move:
		u, outcome, err := actionUpdate(b, v.State, a)
		if err != nil {
			d.logf("%s %s: move %s → %s: %v", r.Name, b.ID, a.From, a.To, err)
			return
		}
		u.IfAssignee, u.IfStatus = beads.Ptr(""), beads.StatusOpen
		if a.Handoff != "" {
			w := d.dispatcherRecord(v, a.Mode, outcome, a.Handoff, nil)
			err = d.commit(ctx, r, b.ID, actorDispatcher, v.State, &w, u)
		} else {
			err = r.BD.Update(ctx, b.ID, actorDispatcher, u)
		}
		if err != nil {
			d.logf("%s %s: move %s → %s: %v", r.Name, b.ID, a.From, a.To, err)
			return
		}
		if a.Event != "" {
			ev.Event, ev.Detail = a.Event, a.Detail
			_ = r.Log.Add(ev)
		}
	case pipeline.Escalate:
		u, outcome, err := actionUpdate(b, v.State, a)
		if err != nil {
			d.logf("%s %s: escalate: %v", r.Name, b.ID, err)
			return
		}
		u.IfAssignee, u.IfStatus = beads.Ptr(""), beads.StatusOpen
		w := d.dispatcherRecord(v, a.Mode, outcome, a.Handoff, a.Question)
		if err := d.commit(ctx, r, b.ID, actorDispatcher, v.State, &w, u); err != nil {
			d.logf("%s %s: escalate: %v", r.Name, b.ID, err)
			return
		}
		d.escalated(ctx, r, b, notify.Decision, w.Question, w.PR)
	case pipeline.PostMerge:
		d.postMerge(ctx, r, v)
	case pipeline.Drop:
		dropped, dependents, err := d.dropBead(ctx, r, v, nil, a.Reason)
		if err != nil {
			d.logf("%s %s: drop: %v", r.Name, b.ID, err)
		}
		// Such a drop is no news, unless beads built on it need the lead.
		if dropped && len(dependents) > 0 {
			d.send(ctx, notify.Notice{Kind: notify.Dropped, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: ev.Link,
				Line: oneLine(a.Reason, 160) + ".", Body: dependents}.Message())
		}
	case pipeline.UpdateBranch:
		detail := a.Reason
		if detail == "" {
			detail = "merged " + r.Branch() + " into the branch; CI reruns, review holds"
		}
		d.updateBranch(ctx, r, v, detail)
	case pipeline.RestartChecks:
		d.restartChecks(ctx, r, v, a)
	case pipeline.Merge:
		d.merge(ctx, r, v, a, events.MergePending)
	case pipeline.Enqueue:
		d.enqueue(ctx, r, v, a)
	case pipeline.Rerun:
		d.rerun(ctx, r, v, a)
	case pipeline.WithFollowups:
		s, err := d.recordFound(ctx, r, v, a)
		if err != nil {
			// Found again next tick: nothing was recorded.
			d.logf("%s %s: record beads to file: %v", r.Name, b.ID, err)
			return
		}
		v.State = s
		v.State, _ = d.fileFound(ctx, r, v)
		d.act(ctx, r, v, a.Then)
	case pipeline.ReadyToMerge:
		ev.Event, ev.Detail = events.ReadyToMerge, a.Head
		d.noticeOnce(ctx, r, ev, notify.Notice{Kind: notify.ReadyToMerge, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: v.PR.URL,
			Line: "Reviewed and green; merge when you are ready."})
	}
}

// ownRecord is the base of a record the dispatcher itself writes, stamped with
// a dispatch- run id and d.Now().
func (d *Dispatcher) ownRecord(mode, outcome string) runrec.Write {
	now := d.Now()
	return runrec.Write{Run: newID(runrec.RunPrefix+"dispatch-", now), Mode: mode, Outcome: outcome, Started: now, Ended: now}
}

// dispatcherRecord is the dispatcher's record of a move or escalation.
func (d *Dispatcher) dispatcherRecord(v pipeline.View, mode, outcome, handoff string, question *contract.Question) runrec.Write {
	w := d.ownRecord(mode, outcome)
	w.Handoff, w.Question = handoff, question
	if v.PR != nil {
		w.PR, w.Head = v.PR.URL, v.PR.HeadRefOid
	} else {
		w.PR = v.State.PR
	}
	return w
}

// escalated logs an escalation and asks the lead the way an engineer asks
// a lead: the recommended path, with OK, Stop and Tell me more. Nothing
// moves on silence; the bead waits for the answer. Without a question q, Stop
// is bound to the bead's latest question in b's state, which an escalation
// without one leaves as it is.
func (d *Dispatcher) escalated(ctx context.Context, r *Repo, b *beads.Bead, kind notify.Kind, q *contract.Question, pr string) {
	s, _ := r.state(ctx, b)
	n := notify.Notice{Kind: kind, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: pr,
		Line:    "It needs you, but no question was recorded. Reply with what to do.",
		Options: []notify.Option{{Label: "Stop", Data: answerData(r.Name, b.ID, s.QuestionID(), "stop")}}}
	if q != nil {
		n.Line = q.Line()
		n.Options = []notify.Option{
			{Label: "OK", Data: answerData(r.Name, b.ID, q.ID, "ok")},
			{Label: "Stop", Data: answerData(r.Name, b.ID, q.ID, "stop")},
			{Label: "Tell me more", Data: answerData(r.Name, b.ID, q.ID, "more")},
		}
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.Escalated, Detail: oneLine(n.Line, 160), Link: pr})
	d.send(ctx, n.Message())
}

// noticeNewBeads logs bead.filed once per bead in listed created since the
// log began.
func (d *Dispatcher) noticeNewBeads(r *Repo, listed []beads.Bead) {
	for _, b := range listed {
		if b.CreatedAt.After(r.Log.First) && !b.Has(beads.DropRequested) && !r.Log.SeenEvent(b.ID, events.BeadFiled) {
			_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadFiled, Detail: strings.Join(b.Labels, " ")})
		}
	}
}

// noticePR logs pr.opened and branch.pushed once per PR and head.
func (d *Dispatcher) noticePR(r *Repo, b *beads.Bead, pr *github.PR) {
	_, _ = r.Log.Once(events.Event{Bead: b.ID, Title: b.Title, Event: events.PROpened, Detail: pr.Describe(), Link: pr.URL})
	if pr.State == github.PROpen {
		_, _ = r.Log.Once(events.Event{Bead: b.ID, Title: b.Title, Event: events.BranchPushed, Detail: pr.HeadRefOid, Link: pr.URL})
	}
}

// rerun records the rerun on the bead, then reruns the failed jobs of each
// workflow run behind the failed checks. The record counts reruns per head
// (pipeline.TriageCI), so it comes first: a rerun GitHub refuses still
// counts, and a run refused every time ends with the lead asked. Without the
// record nothing is rerun; the next tick decides again.
func (d *Dispatcher) rerun(ctx context.Context, r *Repo, v pipeline.View, a pipeline.Rerun) {
	b := v.Bead
	names := make([]string, 0, len(a.Checks))
	for _, c := range a.Checks {
		names = append(names, c.Label())
	}
	why := "the jobs stopped before the checks could finish"
	if a.Kind == pipeline.RerunFlaky {
		why = "the author judged the failure flaky and unrelated to the change"
	}
	w := d.ownRecord(runrec.ModeRerun, b.Stage())
	w.PR, w.Head = v.PR.URL, a.Head
	w.Handoff, w.Rerun = "reran "+strings.Join(names, ", ")+": "+why, pipeline.RerunFacts(a)
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: beads.StatusOpen}
	if err := d.commit(ctx, r, b.ID, actorDispatcher, v.State, &w, u); err != nil {
		d.logf("%s %s: rerun record, nothing rerun: %v", r.Name, b.ID, err)
		return
	}
	done := map[int64]bool{}
	for _, c := range a.Checks {
		id := c.RunID()
		if id == 0 || done[id] {
			continue
		}
		done[id] = true
		if err := r.GH.RerunFailed(ctx, id); err != nil {
			d.logf("%s %s: rerun %d: %v", r.Name, b.ID, id, err)
		}
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.CIRerun, Detail: a.Kind + ": " + strings.Join(names, ", "), Link: v.PR.URL})
}

// recordFound records on the bead the beads a found to file, and returns
// the state after it.
func (d *Dispatcher) recordFound(ctx context.Context, r *Repo, v pipeline.View, a pipeline.WithFollowups) (pipeline.State, error) {
	w := d.ownRecord(runrec.ModeFound, v.Bead.Stage())
	w.PR, w.Head, w.Found = v.State.PR, a.Head, a.Beads
	w.Handoff = "CI passed after the rerun of checks the author judged flaky, so the flake is confirmed"
	if v.PR != nil {
		w.PR = v.PR.URL
	}
	return d.step(ctx, r, v.Bead.ID, actorDispatcher, v.State, &w, beads.Update{IfAssignee: beads.Ptr(""), IfStatus: beads.StatusOpen})
}

const followupMetadata = "factory.followup"

func followupKey(source, title string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(source+"\x00"+title)))
}

// foundBeads recognizes Factory's previously filed follow-ups across all
// statuses. The original source link still identifies older, unmarked beads.
func foundBeads(all []beads.Bead) (titles, keys map[string]bool) {
	titles, keys = map[string]bool{}, map[string]bool{}
	for _, b := range all {
		if b.Status != beads.StatusClosed {
			titles[b.Title] = true
		}
		if key := metadataString(b, followupMetadata); key != "" {
			keys[key] = true
			continue
		}
		for _, dep := range b.Dependencies {
			if dep.Type == "discovered-from" {
				keys[followupKey(dep.DependsOn, b.Title)] = true
			}
		}
	}
	return titles, keys
}

// fileFound files pending follow-ups and records their delivery in the
// source bead's state. A later tick can recognize an earlier create even if
// the result was lost or the follow-up has since been closed.
func (d *Dispatcher) fileFound(ctx context.Context, r *Repo, v pipeline.View) (pipeline.State, bool) {
	b := v.Bead
	if len(v.State.Found) == 0 {
		return v.State, true
	}
	all, err := r.BD.List(ctx, beads.StatusAll, "")
	if err != nil {
		d.logf("%s %s: list beads to file follow-ups: %v", r.Name, b.ID, err)
		return v.State, false
	}
	titles, keys := foundBeads(all)
	var filed []runrec.Bead
	for _, nb := range v.State.Found {
		key := followupKey(b.ID, nb.Title)
		if !titles[nb.Title] && !keys[key] {
			spec := pipeline.FoundSpec(nb)
			spec.Metadata = map[string]json.RawMessage{followupMetadata: json.RawMessage(strconv.Quote(key))}
			id, err := r.BD.File(ctx, actorDispatcher, spec)
			if err != nil {
				d.logf("%s %s: file %q: %v", r.Name, b.ID, nb.Title, err)
				continue
			}
			_ = r.Log.Add(events.Event{Bead: id, Title: nb.Title, Event: events.BeadFiled, Detail: "follow-up of " + b.ID})
			keys[key] = true
		}
		filed = append(filed, nb)
	}
	if len(filed) == 0 {
		return v.State, false
	}
	w := d.ownRecord(runrec.ModeFiled, b.Stage())
	w.PR, w.Found = v.State.PR, filed
	s, err := d.step(ctx, r, b.ID, actorDispatcher, v.State, &w, beads.Update{IfAssignee: beads.Ptr(""), IfStatus: b.Status})
	if err != nil {
		// Filed all the same: the next try finds their delivery markers.
		d.logf("%s %s: record beads filed: %v", r.Name, b.ID, err)
		return v.State, len(filed) == len(v.State.Found)
	}
	return s, len(s.Found) == 0
}

// waitingApproval tells the lead, once per PR head, that checks at the head
// wait for their approval of an environment deployment
// (pipeline.WaitingApproval). The bead keeps waiting.
func (d *Dispatcher) waitingApproval(ctx context.Context, r *Repo, v pipeline.View) {
	checks := pipeline.WaitingApproval(v)
	if len(checks) == 0 {
		return
	}
	b, head := v.Bead, v.PR.HeadRefOid
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.CIWaiting, Detail: "waiting for approval at " + head, Link: v.PR.URL},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: v.PR.URL,
			Line: pipeline.WaitingApprovalLine(checks),
			Body: []string{"Approve it on the PR's workflow run (Review deployments) to let CI run; the bead waits until then."}})
}

// noChecks restarts CI on a PR head whose checks stalled, or tells the lead.
// When pipeline.RestartCI says so, it updates the branch from the base or
// adds an empty commit (the new head starts CI) and records the restart; an
// update conflict sends the bead to its author. A restart that failed records
// nothing, so the next tick tries it again. Otherwise the lead hears of it
// once per head: the bead keeps waiting, and a push starts CI again.
func (d *Dispatcher) noChecks(ctx context.Context, r *Repo, v pipeline.View) {
	b, head := v.Bead, v.PR.HeadRefOid
	if pipeline.RestartCI(v) {
		a := pipeline.RestartFor(v)
		newHead, err := doRestart(ctx, r, v, a)
		switch {
		case err == nil:
			d.restarted(ctx, r, v, a, newHead)
			return
		case a.Method == pipeline.RestartUpdate && isConflict(err):
			d.updateConflicts(ctx, r, v)
			return
		}
		d.logf("%s %s: %s to restart CI, trying again next tick: %v", r.Name, b.ID, a.Method, err)
	}
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.CINone, Detail: "no checks at " + head, Link: v.PR.URL},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: v.PR.URL,
			Line: pipeline.NoChecksLine(v.CI),
			Body: []string{"GitHub may have dropped the event that starts CI. Push to the branch to start it again; closing the PR drops the bead."}})
}

// relevel writes what a change of the product brief changes on the beads of
// notClosed: the priority code computes (pipeline.Relevel) on each whose
// stored one differs, guarded on its status, and the covered marks the brief
// no longer backs (uncover). The brief is read only when a bead is rated or
// marked covered; a failed read changes nothing this tick. The priority
// write changes no bead's refinement hash.
func (d *Dispatcher) relevel(ctx context.Context, r *Repo, notClosed []beads.Bead) {
	if !slices.ContainsFunc(notClosed, func(b beads.Bead) bool {
		return pipeline.Computed(&b) || len(beadtype.GoalCovered(b.Labels)) > 0
	}) {
		return
	}
	brief, err := LoadBrief(ctx, r)
	if err != nil {
		d.logf("%s: relevel: %v", r.Name, err)
		return
	}
	d.mu.Lock()
	red := d.mainRed[r.Name]
	d.mu.Unlock()
	moves := pipeline.Relevel(notClosed, brief.GoalIDs(), red)
	for i := range notClosed {
		b := &notClosed[i]
		p, ok := moves[b.ID]
		if !ok || b.Has(pipeline.PlanEditPending) {
			continue
		}
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{IfStatus: b.Status, Priority: &p}); err != nil {
			if !errors.Is(err, beads.ErrGuard) {
				d.logf("%s %s: relevel: %v", r.Name, b.ID, err)
			}
			continue
		}
		_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadLeveled, Detail: fmt.Sprintf("P%d → P%d", b.Priority, p)})
		b.Priority = p
	}
	d.uncover(ctx, r, notClosed, brief)
}

// uncover removes the covered marks brief no longer backs
// (pipeline.StaleCovered) from the Backlog beads of notClosed, and logs each
// bead that lost some, so its risks wait for the lead's Approve before this
// tick's autoQueue. The list carries no state, so each bead marked covered
// is read for its quotes; one that cannot be read keeps its marks.
func (d *Dispatcher) uncover(ctx context.Context, r *Repo, notClosed []beads.Bead, brief contract.Brief) {
	var marked []beads.Bead
	states := map[string]pipeline.State{}
	for i := range notClosed {
		if len(beadtype.GoalCovered(notClosed[i].Labels)) == 0 {
			continue
		}
		b, s, err := r.read(ctx, notClosed[i].ID)
		if err != nil {
			d.logf("%s %s: uncover: %v", r.Name, notClosed[i].ID, err)
			continue
		}
		marked, states[b.ID] = append(marked, *b), s
	}
	stale := pipeline.StaleCovered(marked, states, brief)
	for i := range notClosed {
		b := &notClosed[i]
		if len(stale[b.ID]) == 0 {
			continue
		}
		remove, err := d.uncoverBead(ctx, r, b.ID)
		if err != nil {
			if !errors.Is(err, beads.ErrGuard) {
				d.logf("%s %s: uncover: %v", r.Name, b.ID, err)
			}
			continue
		}
		b.Labels = slices.DeleteFunc(b.Labels, func(l string) bool { return slices.Contains(remove, l) })
	}
}

// uncoverBead removes from bead id the covered marks the stored brief no
// longer backs, and returns them. It holds the Backlog lock from its own
// read to the write: brief only chose the bead, and a spec that refinement
// or the planner wrote since is judged on its own quotes.
func (d *Dispatcher) uncoverBead(ctx context.Context, r *Repo, id string) ([]string, error) {
	unlock, err := r.lockBacklog(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	cur, s, err := r.read(ctx, id)
	if err != nil {
		return nil, err
	}
	return uncoverHeld(ctx, r, cur, s)
}

// uncoverHeld removes from b, read with its state s under the Backlog lock
// the caller holds, the covered marks the brief as stored now no longer
// backs (pipeline.StaleCovered), guarded on its status, logs the bead as
// uncovered and returns the marks. The brief is read under the lock too, so
// a spec written to the words the lead just saved is held against them.
func uncoverHeld(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State) ([]string, error) {
	if s.PlanEdit != nil || b.Has(pipeline.PlanEditPending) || len(beadtype.GoalCovered(b.Labels)) == 0 {
		return nil, nil
	}
	brief, err := LoadBrief(ctx, r)
	if err != nil {
		return nil, err
	}
	remove := pipeline.StaleCovered([]beads.Bead{*b}, map[string]pipeline.State{b.ID: s}, brief)[b.ID]
	if len(remove) == 0 {
		return nil, nil
	}
	// bd refuses a guard on a write of labels alone: the status is written as it is.
	if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{IfStatus: b.Status, Status: b.Status, Remove: remove}); err != nil {
		return nil, err
	}
	risks := slices.DeleteFunc(beadtype.GoalCovered(b.Labels), func(risk string) bool {
		return !slices.Contains(remove, beadtype.CoveredLabel(risk))
	})
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadUncovered, Detail: strings.Join(risks, ", ")})
	return remove, nil
}

func (d *Dispatcher) queuePolicy() pipeline.QueuePolicy {
	g := d.Global()
	return pipeline.QueuePolicy{Slots: min(g.Cap, g.RepoCap), PathScheduling: g.PathScheduling}
}

// autoQueue puts the shaped beads that may join the queue by themselves in
// it: first those the lead asked to queue (pipeline.Requested), at once and
// with no turn taken; then, on a tick that queued none of those, the rest
// (pipeline.AutoQueue) while it has room, keeping the queue's turns for the
// next tick. A bead that falls short of the bar is logged once a day and
// left for refinement or the lead, and takes no turn (each candidate is
// read in full to check it). A failed join ends this tick's turns, so its
// level is not charged for it. Without the turns, nothing joins this tick;
// starts do not need them.
func (d *Dispatcher) autoQueue(ctx context.Context, r *Repo, notClosed []beads.Bead) {
	var cands []beads.Bead
	for i := range notClosed {
		b := &notClosed[i]
		if !pipeline.Queueable(b) {
			cands = append(cands, *b)
			continue
		}
		full, err := r.BD.Show(ctx, b.ID) // the list leaves out the spec
		if err == nil {
			_, err = pipeline.QueueStage(full)
		}
		if err != nil {
			day := d.Now().Format("2006-01-02")
			if first, _ := r.Log.Once(events.Event{Bead: b.ID, Event: events.QueueRefused, Detail: err.Error() + " (" + day + ")"}); first {
				d.logf("%s %s: %v", r.Name, b.ID, err)
			}
			continue
		}
		cands = append(cands, *b)
	}
	requested := false
	for _, id := range pipeline.Requested(cands) {
		out, err := queueBead(ctx, r, id, d.Now(), "shaped, and the lead had queued it: it joined the queue")
		if err != nil {
			d.logf("%s %s: %v", r.Name, id, err)
		}
		requested = requested || out != ""
	}
	if requested {
		return // the list no longer shows what is in the queue
	}
	if !slices.ContainsFunc(cands, func(b beads.Bead) bool { return pipeline.Queueable(&b) }) {
		return
	}
	turns, err := loadTurns(ctx, r)
	if err != nil {
		d.logf("%s: the queue's turns: %v", r.Name, err)
		return
	}
	taken := turns
	for _, t := range pipeline.AutoQueue(cands, d.queuePolicy(), turns) {
		out, err := queueBead(ctx, r, t.ID, d.Now(), "shaped, with no risk: it joined the queue")
		if err != nil {
			d.logf("%s %s: %v", r.Name, t.ID, err)
		}
		if err != nil || out == "" {
			break
		}
		taken = t.Turns
	}
	if taken != turns {
		if err := storeTurns(ctx, r, taken); err != nil {
			d.logf("%s: the queue's turns: %v", r.Name, err)
		}
	}
}
