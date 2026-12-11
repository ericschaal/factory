package dispatch

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// The lead answers the planner's questions on a Backlog bead from the
// board, with nobody to talk to: RequestReplan keeps the answers on the
// bead and marks it beads.Replan; the dispatcher's planner then replans it
// in a run of its own (maybeReplan), held to that bead, and the change that
// applies its plan ends the replan.

// RequestReplan sends the planner the lead's answers to bead id's questions,
// in order, and their note, for the bead as they saw it (seen,
// pipeline.Hash); with no questions and nothing to add, it sends the bead
// to be planned. An answer that sets the bead for later or closes it does that instead,
// with no planner round (pipeline.PlanSend). It says what happens next.
func RequestReplan(ctx context.Context, r *Repo, id, seen string, answers []pipeline.LeadAnswer, note string) (string, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if pipeline.Hash(b) != seen {
		return "", fmt.Errorf("%s: %w; nothing was sent, look again", id, pipeline.ErrStale)
	}
	if err := pipeline.Replannable(b); err != nil {
		return "", fmt.Errorf("%s: %w", id, err)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	// Nothing new after a failed replan sends the kept answers again.
	retry := len(answers) == 0 && strings.TrimSpace(note) == "" && s.ReplanFailed != "" && s.Answer != ""
	var send pipeline.Send
	if !retry {
		if send, err = pipeline.PlanSend(s.Planning, answers, note, s.PlanRounds); err != nil {
			return "", err
		}
	}
	switch send.Then {
	case contract.ThenClose:
		_ = r.BD.Comment(ctx, id, "", "The lead closed it: "+send.Why)
		return Drop(ctx, r, id, "")
	case contract.ThenPark:
		return setAside(ctx, r, b, s, "The lead set it for later: "+send.Why)
	}
	text := send.Answer
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveReplanRequest})
	if err != nil {
		return "", fmt.Errorf("%s: %w", id, err)
	}
	u.IfAssignee, u.IfStatus = beads.Ptr(""), b.Status
	u.State = pipeline.Step(s, pipeline.Event{At: time.Now(), Answer: text, Replan: true})
	if err := r.BD.Update(ctx, id, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s changed while sending; nothing was sent, look again", id)
	} else if err != nil {
		return "", err
	}
	switch {
	case retry:
		text = "Sent the planner the same answers again."
	case text == "":
		text = "Sent to the planner, to plan it."
	}
	_ = r.BD.Comment(ctx, id, "", text)
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.ReplanAsked, Detail: oneLine(text, 120)})
	return id + " went to the planner: it starts when the dispatcher has a free run slot.", nil
}

// maybeReplan starts the planner on the oldest bead waiting for a replan
// when a run slot is free. A repo runs one planning round at a time,
// refinement or replan, and the lead's answers go first.
func (d *Dispatcher) maybeReplan(ctx context.Context, r *Repo, ctrl *config.Control) {
	model, limited := d.pickModel(ctrl, r.Config().Models.Plan, d.lastStartsOf(events.ReplanStarted))
	if d.planningCount(r) > 0 || !d.hasFreeSlot(r) || ctrl.Paused || limited {
		return
	}
	waiting, err := r.BD.List(ctx, "open,blocked,deferred", beads.Replan)
	if err != nil {
		return
	}
	waiting = slices.DeleteFunc(waiting, func(b beads.Bead) bool { return b.Has(pipeline.PlanEditPending) })
	if len(waiting) == 0 {
		return
	}
	b := pipeline.NextReplan(waiting)
	ws, err := d.preparePlanningWS(ctx, r)
	if err != nil {
		d.logf("%s %s: replan: %v", r.Name, b.ID, err)
		return
	}
	id := newID(runrec.RunPrefix+"replan-", d.Now())
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.ReplanStarted, Run: id, Model: model, Link: logPath(r, id)})
	d.startPlanning(ctx, r, func(ctx context.Context) {
		d.replan(ctx, r, id, ws, b.ID, model)
	})
}

// replan runs the planner on bead, applies its plan, and ends the replan in
// the event log, on model, a pinned id. A failure keeps the lead's answers on the bead and says
// why, for the lead to send it again.
func (d *Dispatcher) replan(ctx context.Context, r *Repo, run, ws, bead, model string) {
	failure, res := d.replanRound(ctx, r, run, ws, bead, model)
	d.removePlanningWS(ctx, r, ws)
	ev := events.Event{Bead: bead, Event: events.ReplanEnded, Run: run, Detail: "replanned"}
	if res.Usage != (agentrun.Usage{}) {
		ev.Usage = &res.Usage
	}
	var limit *agentrun.LimitError
	if errors.As(res.Err, &limit) {
		// It stays marked, and starts again once the limit ends.
		ev.Detail = "usage limit"
		_ = r.Log.Add(ev)
		d.pauseForLimit(model, limit)
		return
	}
	if failure != "" {
		ev.Detail = "failed: " + oneLine(failure, 200)
		if ctx.Err() != nil {
			ev.Detail = "interrupted"
		} else if err := d.replanFailed(ctx, r, bead, run, model, failure); err != nil {
			d.logf("%s %s: replan failed (%s), and recording it failed: %v", r.Name, bead, failure, err)
		}
	}
	_ = r.Log.Add(ev)
}

// replanFailed takes the replan mark off the bead and records why, unless
// the lead took the bead back while the run was going (CancelReplan): it is
// then no longer the planner's, and stays as they left it.
func (d *Dispatcher) replanFailed(ctx context.Context, r *Repo, id, run, model, why string) error {
	unlock, err := r.lockBacklog(ctx) // from the read through the write, as CancelReplan
	if err != nil {
		return err
	}
	defer unlock()
	b, s, err := r.read(ctx, id)
	if err != nil {
		return err
	}
	if !b.Has(beads.Replan) || s.PlanEdit != nil {
		return nil
	}
	now := d.Now()
	w := runrec.Write{Run: run, Mode: runrec.ModeReplan, Model: model, Started: now, Ended: now,
		Outcome: "backlog", Handoff: why}
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveReplanFail, Failure: why})
	if err != nil {
		return err
	}
	u.IfStatus, u.IfAssignee = b.Status, beads.Ptr(b.Assignee)
	return d.commit(ctx, r, id, actorDispatcher, s, &w, u)
}

// replanRound briefs and runs the planner, repairs a rejected plan in the
// same session, and applies a valid one. It returns why it failed, "" when
// it applied a plan, and the run's last result.
func (d *Dispatcher) replanRound(ctx context.Context, r *Repo, run, ws, id, model string) (string, agentrun.Result) {
	in, err := replanInput(ctx, r, id)
	if err != nil {
		return "the planner could not be briefed: " + err.Error(), agentrun.Result{}
	}
	in.Limit = d.Timeout
	if err := writeRunFiles(r, run, map[string]string{"brief.md": in.Brief()}); err != nil {
		return err.Error(), agentrun.Result{}
	}
	spec := agent.Spec{Dir: d.Workspace.RepoDir(ws), Skill: runrec.SkillPlan, Prompt: "replan " + d.Workspace.InputPath(ws, briefPath(r, run)),
		JSONSchema: PlanSchema, PluginDir: r.PluginDir, LogPath: logPath(r, run), PIDPath: pidPath(r, run)}
	if err := d.prepareSpec(ctx, r, run, ws, model, &spec, []string{"brief.md"}); err != nil {
		return "the planner could not start: " + err.Error(), agentrun.Result{}
	}
	var problem string
	res, end, err := d.planningTurns(ctx, model, spec, func(raw []byte, session string) (bool, error) {
		reportProblem(r, events.Event{Bead: id, Run: run, Link: logPath(r, run)}, raw, &problem)
		p, err := schema.Decode[contract.Plan](raw)
		if err != nil {
			return false, err
		}
		if err := p.ReplanScope(id); err != nil {
			return false, err
		}
		if err := checkPlan(ctx, r, p, id); err != nil {
			return false, err
		}
		out, err := ApplyPlan(ctx, r, p, model, session)
		if err != nil {
			return true, fmt.Errorf("its plan could not be filed: %w", err)
		}
		// A change whose guarded write did not hold leaves the mark on,
		// and the next tick would plan it again.
		if b, err := r.BD.Show(ctx, id); err == nil && b.Has(beads.Replan) {
			return true, fmt.Errorf("its plan was filed, but the bead changed meanwhile: %s", oneLine(out, 300))
		}
		return true, nil
	})
	switch end {
	case planningApplied, planningLimit:
		return "", res
	case planningStartErr:
		return "the planner could not start: " + err.Error(), agentrun.Result{}
	case planningApplyErr:
		return err.Error(), res
	case planningKilled:
		return "the planner ran past the timeout, or the dispatcher stopped", res
	default:
		return "the planner's plan did not hold: " + oneLine(err.Error(), 300), res
	}
}

// replanInput is bead id with the lead's answers, its epic and its
// children, as the planner reads them.
func replanInput(ctx context.Context, r *Repo, id string) (contract.ReplanInput, error) {
	b, s, err := r.read(ctx, id)
	if err != nil {
		return contract.ReplanInput{}, err
	}
	in := contract.ReplanInput{ID: b.ID, Title: b.Title, Type: b.Type, Priority: b.Priority,
		Labels:      slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return l == beads.Replan }),
		Description: b.Description, Design: b.Design, Criteria: b.AcceptanceCriteria,
		Questions: s.Planning, Answer: s.Answer, Round: s.PlanRounds}
	all, err := r.BD.List(ctx, beads.StatusAll, "")
	if err != nil {
		return in, err
	}
	in.Epic, in.Siblings, in.Children = family(b, all)
	return in, nil
}

// family is bead b's epic, the other beads in it and b's own children,
// found among all, as the replan brief lists them.
func family(b *beads.Bead, all []beads.Bead) (epic string, siblings, children []string) {
	for _, o := range all {
		switch {
		case o.ID == b.ID:
		case b.Parent != "" && o.ID == b.Parent:
			epic = o.ID + " — " + o.Title
		case b.Parent != "" && o.Parent == b.Parent:
			siblings = append(siblings, listed(o))
		case o.Parent == b.ID:
			children = append(children, listed(o))
		}
	}
	return epic, siblings, children
}

// listed is bead o as the replan brief lists it.
func listed(o beads.Bead) string {
	if o.Status == beads.StatusClosed {
		return o.ID + " — " + o.Title + " (closed)"
	}
	return o.ID + " — " + o.Title
}

// setAside sets Backlog bead b, with state s, aside for the lead
// (pipeline.MoveLater): refinement leaves it until the lead sends it to the
// planner again. why goes on the bead.
func setAside(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State, why string) (string, error) {
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveLater})
	if err != nil {
		return "", fmt.Errorf("%s: %w", b.ID, err)
	}
	u.IfAssignee, u.IfStatus, u.State = beads.Ptr(""), b.Status, s
	if err := r.BD.Update(ctx, b.ID, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s changed meanwhile; nothing was done, look again", b.ID)
	} else if err != nil {
		return "", err
	}
	_ = r.BD.Comment(ctx, b.ID, "", why)
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadParked, Detail: oneLine(why, 120)})
	return b.ID + " is set for later: nothing works on it until you queue it or send it to the planner.", nil
}

// migrateLater rewrites every bead of every repo that carries the Later
// encoding taking a bead back used to write (pipeline.LegacyLater) to the one
// encoding, each in a write guarded on the status and assignee it was read
// with: a bead that moved meanwhile is left to the next start. It runs when
// the dispatcher starts; a repo it cannot read is logged and left as it is.
func (d *Dispatcher) migrateLater(ctx context.Context) {
	for _, r := range d.Repos {
		n, err := migrateLater(ctx, r)
		if err != nil {
			d.logf("%s: rewriting beads set for later: %v", r.Name, err)
		}
		if n > 0 {
			d.logf("%s: rewrote %d beads set for later", r.Name, n)
		}
	}
}

// migrateLater is Dispatcher.migrateLater for repo r: it returns how many
// beads it rewrote.
func migrateLater(ctx context.Context, r *Repo) (int, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded writes
	if err != nil {
		return 0, err
	}
	defer unlock()
	bs, err := r.BD.List(ctx, beads.StatusAll, beads.SetAside)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for i := range bs {
		b := &bs[i]
		s, err := r.state(ctx, b)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.ID, err))
			continue
		}
		m, old := pipeline.LegacyLater(b, s)
		if !old {
			continue
		}
		u := beads.Update{IfAssignee: beads.Ptr(b.Assignee), IfStatus: b.Status, Status: m.Status, Add: m.Add, Remove: m.Remove}
		if !reflect.DeepEqual(m.State, s) {
			// Only a state the migration changed: writing back the empty
			// state of a bead with none would store an unreadable version.
			u.State = m.State
		}
		if err := r.BD.Update(ctx, b.ID, "", u); errors.Is(err, beads.ErrGuard) {
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.ID, err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// clearClosedLeftovers takes the pending markers a close left
// (pipeline.ClosedLeftovers) off every closed bead of every repo, each in a
// write guarded on the status and assignee it was read with: a bead that
// moved meanwhile is left as it is. It runs when the dispatcher starts; a
// repo it cannot read is logged and left as it is.
func (d *Dispatcher) clearClosedLeftovers(ctx context.Context) {
	for _, r := range d.Repos {
		n, err := clearClosedLeftovers(ctx, r)
		if err != nil {
			d.logf("%s: clearing closed beads' pending markers: %v", r.Name, err)
		}
		if n > 0 {
			d.logf("%s: cleared %d closed beads of their pending markers", r.Name, n)
		}
	}
}

// clearClosedLeftovers is Dispatcher.clearClosedLeftovers for repo r: it
// returns how many beads it cleared.
func clearClosedLeftovers(ctx context.Context, r *Repo) (int, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded writes
	if err != nil {
		return 0, err
	}
	defer unlock()
	bs, err := r.BD.List(ctx, beads.StatusClosed, "")
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for i := range bs {
		b := &bs[i]
		s, err := r.state(ctx, b)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.ID, err))
			continue
		}
		m, writeState, left := pipeline.ClosedLeftovers(b, s)
		if !left {
			continue
		}
		u := beads.Update{IfAssignee: beads.Ptr(b.Assignee), IfStatus: b.Status, Status: m.Status, Remove: m.Remove}
		if writeState {
			u.State = m.State
		}
		if err := r.BD.Update(ctx, b.ID, "", u); errors.Is(err, beads.ErrGuard) {
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.ID, err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// Later is the lead's Not now on bead id, for the bead as they saw it (seen;
// "" skips that check, for factory later): it waits in Later until they
// queue it or send it to the planner.
func Later(ctx context.Context, r *Repo, id, seen string) (string, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if seen != "" && pipeline.Hash(b) != seen {
		return "", fmt.Errorf("%s: %w; nothing was done, look again", id, pipeline.ErrStale)
	}
	if err := pipeline.Replannable(b); err != nil {
		return "", fmt.Errorf("%s: %w", id, err)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	return setAside(ctx, r, b, s, "The lead said not now.")
}

// CancelReplan takes bead id back from the planner into Later, as Not now
// leaves a bead (pipeline.MoveReplanCancel). A replan already running still
// files its plan.
func CancelReplan(ctx context.Context, r *Repo, id string) (string, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the write, as replanFailed
	if err != nil {
		return "", err
	}
	defer unlock()
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if !b.Has(beads.Replan) {
		return "", fmt.Errorf("%s is not with the planner", id)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveReplanCancel})
	if err != nil {
		return "", fmt.Errorf("%s: %w", id, err)
	}
	u.IfStatus, u.State = b.Status, s
	if err := r.BD.Update(ctx, id, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s changed meanwhile; nothing was done, look again", id)
	} else if err != nil {
		return "", err
	}
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.ReplanEnded, Detail: "taken back"})
	return id + " is back with you; a replan already running still files its plan.", nil
}
