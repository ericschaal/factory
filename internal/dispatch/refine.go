package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// Backlog refinement: the product owner's second job. A headless
// refine-backlog run reads the beads nobody has queued and returns
// moves: make one ready, rewrite, defer, close a follow-up, file an idea.
// The dispatcher checks them whole, then applies each with a guard, skipping
// a bead that changed since the brief. Its event-log entries are the only
// record of a round: refine.started, one refine.move per applied move, and
// refine.ended with the fingerprint of its brief's backlog plus its writes.

// RefineSchema is the JSON Schema of a refinement result.
var RefineSchema = schema.For[contract.Refine]()

// lastRefine is the last round in the repo's event log, read until a read
// succeeds and then kept as this dispatcher writes new rounds. A failed read
// is not history: the caller waits for the journal instead of taking the repo
// for one that never ran a round.
func (d *Dispatcher) lastRefine(r *Repo) (pipeline.LastRefine, error) {
	d.refineMu.Lock()
	defer d.refineMu.Unlock()
	if l, ok := d.refineLast[r.Name]; ok {
		return l, nil
	}
	l, err := readLastRefine(r)
	if err != nil {
		return pipeline.LastRefine{}, err
	}
	d.refineLast[r.Name] = l
	return l, nil
}

func readLastRefine(r *Repo) (pipeline.LastRefine, error) {
	evs, err := r.Log.Read()
	if err != nil {
		return pipeline.LastRefine{}, fmt.Errorf("read the event log: %w", err)
	}
	var l pipeline.LastRefine
	for _, e := range evs {
		l = l.Next(e)
	}
	return l, nil
}

// noteRefine logs e and keeps the last round up to date. e.Time is now, by
// the dispatcher's clock unless set: a round's own goroutine sets it from
// the clock it started with, as tests replace d.Now while it runs.
//
// The append and the fold share lastRefine's lock, so e reaches the history
// exactly once: folded here when the history was read before the append, and
// read from the journal when it is read after.
func (d *Dispatcher) noteRefine(r *Repo, e events.Event) bool {
	if e.Time.IsZero() {
		e.Time = d.Now()
	}
	d.refineMu.Lock()
	err := r.Log.Add(e)
	if l, ok := d.refineLast[r.Name]; ok && err == nil {
		d.refineLast[r.Name] = l.Next(e)
	}
	d.refineMu.Unlock()
	if err != nil {
		d.logf("%s: record %s: %v", r.Name, e.Event, err)
		return false
	}
	return true
}

// dueRound is a refinement round pipeline.RefineDue says may start, with
// what it read to decide.
type dueRound struct {
	now    pipeline.RefineNow
	forced bool
	room   bool // it may make a bead ready, so it takes turns with builds
	turn   pipeline.SlotTurn
	model  string
	all    []beads.Bead
	brief  contract.Brief
	queue  pipeline.QueuePolicy
}

// refineDue reads whether a refinement round is due. It runs before the
// tick's starts, so the round and new builds can take turns for a free slot
// (pipeline.TakeTurns). It returns nil when no round is due.
func (d *Dispatcher) refineDue(ctx context.Context, r *Repo, ctrl *config.Control, fetched bool) *dueRound {
	now := d.Now()
	last, err := d.lastRefine(r)
	if err != nil {
		d.logf("%s: refinement waits: %v", r.Name, err)
		return nil
	}
	if last.Lost(now, d.Timeout) && d.planningCount(r) == 0 {
		if _, err := agent.CleanupStale(ctx, pidPath(r, last.Run)); err != nil {
			d.logf("%s: waiting for refinement %s to stop: %v", r.Name, last.Run, err)
			return nil
		}
		if !d.noteRefine(r, events.Event{Event: events.RefineEnded, Run: last.Run, Detail: pipeline.LostRound}) {
			return nil
		}
		if last, err = d.lastRefine(r); err != nil {
			d.logf("%s: refinement waits: %v", r.Name, err)
			return nil
		}
	}
	model, limited := d.pickModel(ctrl, r.Config().Models.Refine, d.lastStartsOf(events.RefineStarted))
	n := pipeline.RefineNow{
		Fetched:  fetched,
		Paused:   ctrl.Paused || limited,
		FreeSlot: d.hasFreeSlot(r),
		Planning: d.planningCount(r) > 0,
		Forced:   slices.Contains(ctrl.Refine, controlKey(r)),
		Last:     last, Now: now, Timeout: d.Timeout,
	}
	if !n.Possible() {
		return nil
	}
	all, err := r.BD.ListFull(ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		d.logf("%s: refinement: bd list: %v", r.Name, err)
		return nil
	}
	all = pipeline.Undropped(all) // the tick's drop step has them
	brief, err := LoadBrief(ctx, r)
	if err != nil {
		d.logf("%s: refinement: %v", r.Name, err)
		return nil
	}
	queue := d.queuePolicy()
	n.Fingerprint = pipeline.Fingerprint(all, queue, briefPrint(brief))
	if !pipeline.RefineDue(n) {
		return nil
	}
	room := pipeline.QueueRoom(all, queue) > 0 || pipeline.ApprovalRoom(all, queue.Slots) > 0
	return &dueRound{now: n, forced: n.Forced, room: room, turn: last.Turn, model: model, all: all, brief: brief, queue: queue}
}

// maybeRefine starts the due round when a slot is still free after the
// tick's starts. took is who took a slot the round and a new build both
// wanted: a build's turn is recorded, so the round goes next, even across a
// restart. A round that displaced a build for its turn and then could not
// start passes the turn on, so that it does not hold the builds back while
// it waits.
func (d *Dispatcher) maybeRefine(ctx context.Context, r *Repo, due *dueRound, took pipeline.SlotTurn) {
	if due == nil {
		return
	}
	if took == pipeline.TurnBuild {
		d.noteRefine(r, events.Event{Event: events.RefineWaited})
		return
	}
	now := due.now
	now.Planning = d.planningCount(r) > 0
	now.FreeSlot = d.hasFreeSlot(r)
	if !now.Possible() {
		return
	}
	if !d.startRefine(ctx, r, due, took) && took == pipeline.TurnRefine {
		d.passTurn(r)
	}
}

// startRefine prepares the due round's workspace, records its start and
// runs it. It reports whether the round started.
func (d *Dispatcher) startRefine(ctx context.Context, r *Repo, due *dueRound, took pipeline.SlotTurn) bool {
	// Refinement judges beads against the code, so it reads origin's default
	// branch as fetched now, not the lead's checkout, which may be behind,
	// in a new workspace of its own. A failure keeps a forced request for
	// the next tick.
	ws, err := d.preparePlanningWS(ctx, r)
	if err != nil {
		d.logf("%s: refinement: %v", r.Name, err)
		return false
	}
	// The request is used once, and the round does not start until it is
	// cleared, so a control file the dispatcher cannot write does not spend
	// a run every tick.
	if due.forced {
		if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) {
			c.Refine = slices.DeleteFunc(c.Refine, func(s string) bool { return s == controlKey(r) })
		}); err != nil {
			d.logf("%s: refinement waits: clear the forced refinement request: %v", r.Name, err)
			d.removePlanningWS(ctx, r, ws)
			return false
		}
	}
	id := newID(runrec.RunPrefix+"refine-", d.Now())
	ev := events.Event{Event: events.RefineStarted, Run: id, Link: logPath(r, id), Model: due.model}
	if took == pipeline.TurnRefine {
		ev.Detail = pipeline.RefineTurn
	}
	if !d.noteRefine(r, ev) {
		if due.forced {
			d.restoreRefineRequest(ctx, r)
		}
		d.removePlanningWS(ctx, r, ws)
		return false
	}
	clock := d.Now
	d.startPlanning(ctx, r, func(ctx context.Context) {
		d.refine(ctx, r, clock, id, ws, due.model, due.brief, due.all, due.queue)
	})
	return true
}

// passTurn gives the next contested slot to a build. The turn is kept in
// memory only, as the journal has no event for a round that did not start.
func (d *Dispatcher) passTurn(r *Repo) {
	d.refineMu.Lock()
	defer d.refineMu.Unlock()
	if l, ok := d.refineLast[r.Name]; ok {
		d.refineLast[r.Name] = l.TookTurn()
	}
}

// restoreRefineRequest puts back the request a round cleared and then could
// not record its start for, so the lead's request is tried again instead of
// lost. It outlives ctx: a dispatcher that is stopping still keeps the
// request.
func (d *Dispatcher) restoreRefineRequest(ctx context.Context, r *Repo) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) { addRefineRequest(c, r) }); err != nil {
		d.logf("%s: restore the forced refinement request: %v; ask again with factory refine", r.Name, err)
	}
}

// addRefineRequest asks for a manual round in r, once however often it is
// called.
func addRefineRequest(c *config.Control, r *Repo) {
	if !slices.Contains(c.Refine, controlKey(r)) {
		c.Refine = append(c.Refine, controlKey(r))
	}
}

// refine runs one round in the workspace ws, applies it, ends it in the event
// log with the fingerprint of the backlog and brief it read plus its own
// writes (so its own writes do not start another, and a change someone else
// made while it ran does), and sends the lead one short message.
func (d *Dispatcher) refine(ctx context.Context, r *Repo, clock func() time.Time, id, ws, model string, brief contract.Brief, all []beads.Bead, queue pipeline.QueuePolicy) {
	notice, failure, res, applied, w := d.refineRound(ctx, r, clock, id, ws, model, brief, all, queue)
	d.removePlanningWS(ctx, r, ws)
	now := pipeline.RoundFingerprint(all, w.writes, queue, briefPrint(brief))
	ev := events.Event{Event: events.RefineEnded, Run: id, Detail: pipeline.EndFingerprint(applied, w.outdated, now), Time: clock()}
	ev.Measure(model, res)
	limit, limited := errors.AsType[*agentrun.LimitError](res.Err)
	if limited {
		ev.Stop = events.StopUsageLimit
	}
	d.noteRefine(r, ev)
	if limited {
		d.pauseForLimit(model, limit)
	}
	if failure != "" {
		d.logf("%s: %s", r.Name, failure) // nothing for the lead to do: the next round tries again
	}
	if notice != nil {
		notice.Title = r.Name
		d.send(ctx, notice.Message())
	}
}

// refineRound briefs and runs the agent, repairs a rejected result in the
// same session, and applies a valid one. It returns the lead's notice (nil
// when the round changed nothing), why the round failed if it did, the run's
// last result, whether a result was applied, and what applying it wrote.
func (d *Dispatcher) refineRound(ctx context.Context, r *Repo, clock func() time.Time, id, ws, model string, brief contract.Brief, all []beads.Bead, queue pipeline.QueuePolicy) (*notify.Notice, string, agentrun.Result, bool, roundWrites) {
	in := contract.RefineInput{
		Product: brief, Backlog: pipeline.Backlog(all), InFlight: pipeline.InFlight(all),
		Ready: pipeline.QueueRoom(all, queue), Approval: pipeline.ApprovalRoom(all, queue.Slots),
		Plan: pipeline.PlanSlots(all, queue.Slots), Limit: d.Timeout,
	}
	closed, err := r.BD.List(ctx, beads.StatusClosed, "")
	if err != nil {
		return nil, "Backlog refinement failed: bd list: " + err.Error(), agentrun.Result{}, false, roundWrites{}
	}
	for _, b := range append(all, closed...) {
		in.Titles = append(in.Titles, strings.ToLower(strings.TrimSpace(b.Title)))
	}
	if err := writeRunFiles(r, id, map[string]string{"brief.md": in.Brief()}); err != nil {
		return nil, "Backlog refinement failed: " + err.Error(), agentrun.Result{}, false, roundWrites{}
	}
	spec := agent.Spec{Dir: d.Workspace.RepoDir(ws), Skill: "refine-backlog", Prompt: d.Workspace.InputPath(ws, briefPath(r, id)),
		JSONSchema: RefineSchema, PluginDir: r.PluginDir, LogPath: logPath(r, id), PIDPath: pidPath(r, id)}
	if err := d.prepareSpec(ctx, r, id, ws, model, &spec, []string{"brief.md"}); err != nil {
		return nil, "Backlog refinement could not start: " + err.Error(), agentrun.Result{}, false, roundWrites{}
	}
	var notice *notify.Notice
	var w roundWrites
	var problem string
	res, end, err := d.planningTurns(ctx, model, spec, func(raw []byte, session string) (bool, error) {
		reportProblem(d.logf, r, events.Event{Run: id, Link: logPath(r, id)}, raw, &problem)
		out, err := schema.Decode[contract.Refine](raw)
		if err != nil {
			return false, err
		}
		if err := out.Check(in); err != nil {
			return false, err
		}
		notice, w = d.applyRefine(ctx, r, clock, id, in, out, model, session)
		return true, w.err
	})
	switch end {
	case pipeline.PlanningApplied:
		return notice, "", res, true, w
	case pipeline.PlanningApplyErr:
		return notice, "Backlog refinement could not apply all writes: " + pipeline.OneLine(err.Error(), 400), res, false, w
	case pipeline.PlanningLimit:
		return nil, "", res, false, roundWrites{}
	case pipeline.PlanningStartErr:
		return nil, "Backlog refinement could not start: " + err.Error(), agentrun.Result{}, false, roundWrites{}
	case pipeline.PlanningKilled:
		return nil, "Backlog refinement stopped: it ran past the timeout, or the dispatcher stopped.", res, false, roundWrites{}
	default:
		return nil, "Backlog refinement failed: " + pipeline.OneLine(err.Error(), 400) + "\nLog: " + spec.LogPath, res, false, roundWrites{}
	}
}

// RequestRefine asks the dispatcher for a manual refinement round in r,
// even when the backlog is unchanged or the queue is full.
func RequestRefine(ctrl config.ControlFile, r *Repo) (string, error) {
	last, err := readLastRefine(r)
	if err != nil {
		return "", err
	}
	if _, err := ctrl.Update(func(c *config.Control) { addRefineRequest(c, r) }); err != nil {
		return "", err
	}
	msg := "Refinement asked for " + r.Name + ": it starts at the dispatcher's next tick with a free run slot, and reports on Telegram."
	if last.Live(time.Now(), DefaultTimeout) {
		msg = "A refinement round is running in " + r.Name + " now; another starts after it, at the next tick with a free run slot."
	}
	return msg, nil
}
