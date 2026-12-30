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
	"github.com/ericschaal/factory/internal/beads/beadtype"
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
		Forced:   slices.Contains(ctrl.Refine, controlKey(r)),
		Last:     last, Now: now, Timeout: d.Timeout,
	}
	if d.planningCount(r) > 0 || !n.Possible() {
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
	return &dueRound{forced: n.Forced, room: room, turn: last.Turn, model: model, all: all, brief: brief, queue: queue}
}

// maybeRefine starts the due round when a slot is still free after the
// tick's starts. took is who took a slot the round and a new build both
// wanted: a build's turn is recorded, so the round goes next, even across a
// restart.
func (d *Dispatcher) maybeRefine(ctx context.Context, r *Repo, due *dueRound, took pipeline.SlotTurn) {
	if due == nil {
		return
	}
	if took == pipeline.TurnBuild {
		d.noteRefine(r, events.Event{Event: events.RefineWaited})
		return
	}
	if d.planningCount(r) > 0 || !d.hasFreeSlot(r) {
		return
	}
	// Refinement judges beads against the code, so it reads origin's default
	// branch as fetched now, not the lead's checkout, which may be behind,
	// in a new workspace of its own. A failure keeps a forced request for
	// the next tick.
	ws, err := d.preparePlanningWS(ctx, r)
	if err != nil {
		d.logf("%s: refinement: %v", r.Name, err)
		return
	}
	id := newID(runrec.RunPrefix+"refine-", d.Now())
	ev := events.Event{Event: events.RefineStarted, Run: id, Link: logPath(r, id), Model: due.model}
	if took == pipeline.TurnRefine {
		ev.Detail = pipeline.RefineTurn
	}
	if !d.noteRefine(r, ev) {
		if err := d.Workspace.Remove(ctx, ws); err != nil {
			d.logf("%s: removing the refinement's workspace: %v", r.Name, err)
		}
		return
	}
	if due.forced {
		if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) {
			c.Refine = slices.DeleteFunc(c.Refine, func(s string) bool { return s == controlKey(r) })
		}); err != nil {
			d.logf("%s: clear the forced refinement request: %v", r.Name, err)
		}
	}
	clock := d.Now
	d.startPlanning(ctx, r, func(ctx context.Context) {
		d.refine(ctx, r, clock, id, ws, due.model, due.brief, due.all, due.queue)
	})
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
		reportProblem(r, events.Event{Run: id, Link: logPath(r, id)}, raw, &problem)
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
	case planningApplied:
		return notice, "", res, true, w
	case planningApplyErr:
		return notice, "Backlog refinement could not apply all writes: " + pipeline.OneLine(err.Error(), 400), res, false, w
	case planningLimit:
		return nil, "", res, false, roundWrites{}
	case planningStartErr:
		return nil, "Backlog refinement could not start: " + err.Error(), agentrun.Result{}, false, roundWrites{}
	case planningKilled:
		return nil, "Backlog refinement stopped: it ran past the timeout, or the dispatcher stopped.", res, false, roundWrites{}
	default:
		return nil, "Backlog refinement failed: " + pipeline.OneLine(err.Error(), 400) + "\nLog: " + spec.LogPath, res, false, roundWrites{}
	}
}

// applyRefine applies a checked result: each move in one guarded write that
// holds only while the bead is as the brief showed it, then the ideas. It
// returns the lead's message, and what it wrote.
func (d *Dispatcher) applyRefine(ctx context.Context, r *Repo, clock func() time.Time, id string, in contract.RefineInput, out contract.Refine, model, session string) (*notify.Notice, roundWrites) {
	brief := map[string]contract.BacklogBead{}
	for _, b := range in.Backlog {
		brief[b.ID] = b
	}
	done := map[string]int{}
	var ready []string // the beads made ready, for the lead
	skipped, rw := 0, roundWrites{}
	for _, m := range out.Moves {
		if m.Action == "rate" {
			if w, err := d.rate(ctx, r, id, m); err != nil {
				rw.skip(m.ID, m.Action, err)
				skipped++
			} else {
				rw.writes = append(rw.writes, w)
				done[m.Action]++
			}
			continue
		}
		cur, u, err := d.move(ctx, r, clock, id, brief[m.ID], m, model, session)
		if cur == nil {
			rw.skip(m.ID, m.Action, err)
			skipped++
			continue
		}
		write := roundWrite(m.ID, u)
		if m.Spec != nil {
			write.WritePaths = m.Spec.WritePaths
		}
		rw.writes = append(rw.writes, write)
		done[m.Action]++
		title := cur.Title
		if m.Spec != nil {
			title = m.Spec.Title
		}
		detail := m.Action + ": " + pipeline.OneLine(m.Reason, 200)
		if cur.Has(pipeline.QueueRequest) && slices.Contains(u.Remove, pipeline.QueueRequest) {
			detail += pipeline.RequestCleared
		}
		_ = r.Log.Add(events.Event{Bead: m.ID, Title: title, Event: events.RefineMove, Run: id, Detail: detail})
		if m.Action == "ready" {
			ready = append(ready, fmt.Sprintf("%s (%s)", title, m.ID))
		}
	}
	for _, idea := range out.Ideas {
		spec := beads.Spec{Source: beadtype.Refine, Title: idea.Title, Type: idea.Type, Description: idea.Description,
			Priority: pipeline.Level(idea.Urgent == "yes", idea.Type == "bug", idea.Goal, in.Product.GoalIDs(), false), Status: beads.StatusDeferred,
			Labels: ideaLabels(idea.Rating)}
		bid, err := r.BD.File(ctx, pipeline.ActorRefine, spec)
		if err != nil {
			rw.err = errors.Join(rw.err, fmt.Errorf("file idea %q: %w", idea.Title, err))
			skipped++
			continue
		}
		rw.writes = append(rw.writes, pipeline.RoundWrite{ID: bid, Filed: true, Text: &spec})
		done["idea"]++
		_ = r.Log.Add(events.Event{Bead: bid, Title: idea.Title, Event: events.RefineMove, Run: id, Detail: "idea: filed deferred"})
	}
	if notes := strings.TrimSpace(out.Notes); notes != "" {
		_ = r.Log.Add(events.Event{Event: events.RefineNotes, Run: id, Detail: pipeline.OneLine(notes, 1000)})
	}
	if skipped > 0 {
		d.logf("%s: refinement %s skipped %d moves: changed since the brief, or could not be written", r.Name, id, skipped)
	}
	return refineMessage(done, ready), rw
}

type roundWrites struct {
	writes   []pipeline.RoundWrite
	outdated bool
	err      error
}

func (w *roundWrites) skip(id, action string, err error) {
	switch {
	case errors.Is(err, beads.ErrGuard), errors.Is(err, beads.ErrNotFound):
		w.outdated = true
	case err != nil:
		w.err = errors.Join(w.err, fmt.Errorf("%s %s: %w", action, id, err))
	}
}

// roundWrite is the update u a move wrote to bead id, with its values.
func roundWrite(id string, u beads.Update) pipeline.RoundWrite {
	w := pipeline.RoundWrite{ID: id, Status: u.Status, Add: u.Add, Remove: u.Remove}
	if t := u.Text; t != nil {
		w.Text = &beads.Spec{Title: t.Title, Description: t.Description, Acceptance: t.Acceptance, Design: t.Design}
	}
	return w
}

// ideaLabels are a new idea's rating labels.
func ideaLabels(rt contract.Rating) []string {
	add, _ := pipeline.RatingLabels(&beads.Bead{}, rt.Urgent, rt.Goal)
	return add
}

// rate applies a rate move: the bead's rating labels alone, on a bead in the
// backlog or in flight, guarded on its status; the next tick relevels it.
func (d *Dispatcher) rate(ctx context.Context, r *Repo, run string, m contract.Move) (pipeline.RoundWrite, error) {
	cur, err := r.BD.Show(ctx, m.ID)
	if err != nil {
		return pipeline.RoundWrite{}, err
	}
	if cur.Status == beads.StatusClosed || cur.Has(pipeline.PlanEditPending) {
		return pipeline.RoundWrite{}, beads.ErrGuard
	}
	add, remove := pipeline.RerateLabels(cur, m.Rating.Urgent, m.Rating.Goal)
	w := pipeline.RoundWrite{ID: m.ID, Add: add, Remove: remove}
	if len(add)+len(remove) == 0 {
		return w, nil
	}
	if err := r.BD.Update(ctx, m.ID, actorDispatcher, beads.Update{IfStatus: cur.Status, IfRevision: cur.Revision, Add: add, Remove: remove}); err != nil {
		return pipeline.RoundWrite{}, err
	}
	_ = r.Log.Add(events.Event{Bead: m.ID, Title: cur.Title, Event: events.RefineMove, Run: run, Detail: "rate: " + pipeline.OneLine(m.Reason, 200)})
	return w, nil
}

// move writes refinement move m of round run on a bead the brief showed as
// shown, in one guarded write while the bead is still as shown, and holds
// the repo's Backlog lock from the read to the write. A move the move table
// refuses is logged and writes nothing.
func (d *Dispatcher) move(ctx context.Context, r *Repo, clock func() time.Time, run string, shown contract.BacklogBead, m contract.Move, model, session string) (*beads.Bead, beads.Update, error) {
	unlock, err := r.lockBacklog(ctx)
	if err != nil {
		return nil, beads.Update{}, err
	}
	defer unlock()
	cur, s, err := r.read(ctx, m.ID)
	if err != nil {
		return nil, beads.Update{}, err
	}
	if pipeline.Hash(cur) != shown.Hash {
		return nil, beads.Update{}, beads.ErrGuard
	}
	decided, err := pipeline.RefineMove(cur, s, m, shown.Closable)
	if err != nil {
		d.logf("%s %s: refinement %s skipped: %v", r.Name, m.ID, m.Action, err)
		return nil, beads.Update{}, nil
	}
	u := refineUpdate(cur, decided)
	w := runrec.Write{Run: run, Skill: runrec.SkillRefine, Mode: m.Action, Model: model, Session: session,
		Started: clock(), Ended: clock(), Outcome: m.Action, Handoff: m.Reason + "\n\n" + before(cur)}
	if m.Spec != nil {
		w.Covered = contract.Recorded(m.Spec.Goal, m.Spec.Covered)
	}
	if err := d.commit(ctx, r, m.ID, actorDispatcher, decided.State, &w, u); err != nil {
		return nil, beads.Update{}, err
	}
	return cur, u, nil
}

// refineUpdate is refinement's decision w on bead cur as one bd update,
// guarded on cur as read: a direct bd edit can change the spec or answers
// without taking a claim.
func refineUpdate(cur *beads.Bead, w pipeline.RefineWrite) beads.Update {
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: cur.Status, IfRevision: cur.Revision,
		Status: w.Status, Add: w.Add, Remove: w.Remove}
	if t := w.Text; t != nil {
		u.Text = &beads.Text{Title: t.Title, Description: t.Description, Acceptance: t.Acceptance, Design: t.Design, Priority: t.Priority}
	}
	return u
}

// before is the bead as it was, kept in the move's record so the lead can
// put it back by hand.
func before(b *beads.Bead) string {
	return fmt.Sprintf("Before: %s, P%d, labels %s\nTitle: %s\nDescription:\n%s\nDesign:\n%s\nCriteria:\n%s",
		b.Status, b.Priority, strings.Join(b.Labels, " "), b.Title, b.Description, b.Design, b.AcceptanceCriteria)
}

// refineReady is how many beads made ready the refinement notice names.
const refineReady = 3

// refineMessage is the lead's notice of a round: a count line, and the beads
// made ready, since those are what the factory builds next. The rest is in
// the event log. A round that changed nothing sends nothing.
func refineMessage(done map[string]int, ready []string) *notify.Notice {
	var parts []string
	for _, k := range []struct{ key, word string }{{"ready", "made ready"}, {"update", "updated"}, {"rate", "rated"}, {"plan", "sent to the planner"}, {"defer", "deferred"}, {"close", "closed"}, {"idea", "new ideas"}} {
		if n := done[k.key]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, k.word))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	if more := len(ready) - refineReady; more > 0 {
		ready = append(ready[:refineReady], fmt.Sprintf("and %d more", more))
	}
	n := &notify.Notice{Kind: notify.Refined, Line: strings.Join(parts, ", ") + "."}
	for _, l := range ready {
		n.Body = append(n.Body, "Ready: "+l)
	}
	return n
}

// RequestRefine asks the dispatcher for a manual refinement round in r,
// even when the backlog is unchanged or the queue is full.
func RequestRefine(ctrl config.ControlFile, r *Repo) (string, error) {
	last, err := readLastRefine(r)
	if err != nil {
		return "", err
	}
	if _, err := ctrl.Update(func(c *config.Control) {
		if !slices.Contains(c.Refine, controlKey(r)) {
			c.Refine = append(c.Refine, controlKey(r))
		}
	}); err != nil {
		return "", err
	}
	msg := "Refinement asked for " + r.Name + ": it starts at the dispatcher's next tick with a free run slot, and reports on Telegram."
	if last.Live(time.Now(), DefaultTimeout) {
		msg = "A refinement round is running in " + r.Name + " now; another starts after it, at the next tick with a free run slot."
	}
	return msg, nil
}
