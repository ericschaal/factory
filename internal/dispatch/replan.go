package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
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
// in a run of its own (maybeReplan), held to that bead, and the groom that
// applies its plan ends the replan.

// RequestReplan sends the planner the lead's answers to bead id's questions,
// in order, and their note, for the bead as they saw it (seen,
// pipeline.Hash); with no questions and nothing to add, it sends the bead
// to be planned. An answer that parks or closes the bead does that instead,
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
		return Drop(ctx, r, id)
	case contract.ThenPark:
		return park(ctx, r, b, s, "The lead parked it: "+send.Why)
	}
	text := send.Answer
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: b.Status, Add: []string{beads.Replan}, Remove: []string{beads.SetAside, pipeline.RefineSent},
		State: pipeline.Step(s, pipeline.Event{At: time.Now(), Answer: text, Replan: true})}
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
	model := r.Cfg.Models.Plan.First()
	free := ctrl.Cap-len(d.liveRuns())-d.refining(nil) > 0 && d.Global.RepoCap-len(d.liveIn(r))-d.refining(r) > 0
	if d.refining(r) > 0 || !free || d.paused(ctrl, model) != "" {
		return
	}
	waiting, err := r.BD.List(ctx, "open,blocked,deferred", beads.Replan)
	if err != nil || len(waiting) == 0 {
		return
	}
	b := pipeline.NextReplan(waiting)
	ws := refineWS(r)
	err = r.fetch(ctx)
	if err == nil {
		err = r.syncMirror(ctx)
	}
	if err == nil {
		err = d.Workspace.Remove(ctx, ws)
	}
	if err == nil {
		_, err = d.Workspace.Clone(ctx, r, ws, r.Cfg.Repo.DefaultBranch, r.Cfg.Repo.DefaultBranch)
	}
	if err != nil {
		d.logf("%s %s: replan: %v", r.Name, b.ID, err)
		return
	}
	id := newID(runrec.RunPrefix+"replan-", d.Now())
	d.mu.Lock()
	d.refines[r.Name] = &refineRun{}
	d.mu.Unlock()
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.ReplanStarted, Run: id, Link: logPath(r, id)})
	d.refineWG.Add(1)
	go d.replan(context.Background(), r, id, ws, b.ID)
}

// replan runs the planner on bead, applies its plan, and ends the replan in
// the event log. A failure keeps the lead's answers on the bead and says
// why, for the lead to send it again.
func (d *Dispatcher) replan(ctx context.Context, r *Repo, run, ws, bead string) {
	defer d.refineWG.Done()
	failure, res := d.replanRound(ctx, r, run, ws, bead)
	if err := d.Workspace.Remove(ctx, ws); err != nil {
		d.logf("%s: removing the replan's workspace: %v", r.Name, err)
	}
	d.mu.Lock()
	delete(d.refines, r.Name)
	d.mu.Unlock()
	ev := events.Event{Bead: bead, Event: events.ReplanEnded, Run: run, Detail: "replanned"}
	if res.Usage != (agentrun.Usage{}) {
		ev.Usage = &res.Usage
	}
	var limit *agentrun.LimitError
	if errors.As(res.Err, &limit) {
		// It stays marked, and starts again once the limit ends.
		ev.Detail = "usage limit"
		_ = r.Log.Add(ev)
		d.pauseForLimit(ctx, r.Cfg.Models.Plan.First(), limit)
		return
	}
	if failure != "" {
		ev.Detail = "failed: " + oneLine(failure, 200)
		if err := d.replanFailed(ctx, r, bead, run, failure); err != nil {
			d.logf("%s %s: replan failed (%s), and recording it failed: %v", r.Name, bead, failure, err)
		}
	}
	_ = r.Log.Add(ev)
}

// replanFailed takes the replan mark off the bead and records why.
func (d *Dispatcher) replanFailed(ctx context.Context, r *Repo, id, run, why string) error {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return err
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return err
	}
	w := runrec.Write{Run: run, Mode: runrec.ModeReplan, Model: r.Cfg.Models.Plan.First(), Started: time.Now(), Ended: time.Now(),
		Outcome: "backlog", Handoff: why}
	_, err = r.commit(ctx, id, actorDispatcher, s, &w, beads.Update{Remove: []string{beads.Replan}}, time.Now(), func(error) {})
	return err
}

// replanRound briefs and runs the planner, repairs a rejected plan in the
// same session, and applies a valid one. It returns why it failed, "" when
// it applied a plan, and the run's last result.
func (d *Dispatcher) replanRound(ctx context.Context, r *Repo, run, ws, id string) (string, agentrun.Result) {
	in, err := replanInput(ctx, r, id)
	if err != nil {
		return "the planner could not be briefed: " + err.Error(), agentrun.Result{}
	}
	if err := os.MkdirAll(runDir(r, run), 0o755); err != nil {
		return err.Error(), agentrun.Result{}
	}
	if err := os.WriteFile(briefPath(r, run), []byte(in.Brief()), 0o644); err != nil {
		return err.Error(), agentrun.Result{}
	}
	model := r.Cfg.Models.Plan.First()
	spec := agent.Spec{Dir: d.Workspace.RepoDir(ws), Skill: runrec.SkillPlan, Prompt: "replan " + d.Workspace.InputPath(ws, briefPath(r, run)),
		JSONSchema: PlanSchema, PluginDir: r.PluginDir, LogPath: logPath(r, run), PIDPath: pidPath(r, run)}
	if err := d.prepareSpec(ctx, r, run, ws, model, &spec, []string{"brief.md"}); err != nil {
		return "the planner could not start: " + err.Error(), agentrun.Result{}
	}
	for turn := 0; ; turn++ {
		a, err := d.start(ctx, model, spec)
		if err != nil {
			return "the planner could not start: " + err.Error(), agentrun.Result{}
		}
		d.mu.Lock()
		if rr := d.refines[r.Name]; rr != nil {
			rr.run = a
		}
		d.mu.Unlock()
		stop := time.AfterFunc(d.Timeout, a.Kill)
		res := a.Wait()
		stop.Stop()
		var limit *agentrun.LimitError
		if errors.As(res.Err, &limit) {
			return "", res
		}
		err = errNoResult
		var p contract.Plan
		if res.Structured != nil {
			if p, err = schema.Decode[contract.Plan](res.Structured); err == nil {
				if err = p.ReplanScope(id); err == nil {
					err = checkPlan(ctx, r, p, id)
				}
			}
		}
		if err == nil {
			out, err := ApplyPlan(ctx, r, p, model, res.SessionID)
			if err != nil {
				return "its plan could not be filed: " + err.Error(), res
			}
			// A groom whose guarded write did not hold leaves the mark on,
			// and the next tick would plan it again.
			if b, err := r.BD.Show(ctx, id); err == nil && b.Has(beads.Replan) {
				return "its plan was filed, but the bead changed meanwhile: " + oneLine(out, 300), res
			}
			return "", res
		}
		if res.Killed {
			return "the planner ran past the timeout, or the dispatcher stopped", res
		}
		if turn == pipeline.MaxRepairs {
			return "the planner's plan did not hold: " + oneLine(err.Error(), 300), res
		}
		if errors.Is(err, errNoResult) {
			err = nil
		}
		spec.Resume, spec.SessionID, spec.Skill, spec.Prompt = true, res.SessionID, "", pipeline.RepairPrompt(err)
	}
}

// replanInput is bead id with the lead's answers and its epic, as the
// planner reads them.
func replanInput(ctx context.Context, r *Repo, id string) (contract.ReplanInput, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return contract.ReplanInput{}, err
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return contract.ReplanInput{}, err
	}
	in := contract.ReplanInput{ID: b.ID, Title: b.Title, Type: b.Type, Priority: b.Priority,
		Labels:      slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return l == beads.Replan }),
		Description: b.Description, Design: b.Design, Criteria: b.AcceptanceCriteria,
		Questions: s.Planning, Answer: s.Answer, Round: s.PlanRounds}
	if b.Parent != "" {
		all, err := r.BD.List(ctx, "open,in_progress,blocked,deferred,closed", "")
		if err != nil {
			return in, err
		}
		for _, o := range all {
			switch {
			case o.ID == b.Parent:
				in.Epic = o.ID + " — " + o.Title
			case o.Parent == b.Parent && o.ID != b.ID:
				sib := o.ID + " — " + o.Title
				if o.Status == "closed" {
					sib += " (closed)"
				}
				in.Siblings = append(in.Siblings, sib)
			}
		}
	}
	return in, nil
}

// park sets Backlog bead b, with state s, aside for the lead: deferred,
// with the planner's questions taken off, and left alone by refinement
// until the lead sends it to the planner again. why goes on the bead.
func park(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State, why string) (string, error) {
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: b.Status, Status: "deferred", Add: []string{beads.SetAside},
		Remove: []string{beads.Replan, pipeline.RefineSent}, State: pipeline.Parked(s)}
	if err := r.BD.Update(ctx, b.ID, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s changed meanwhile; nothing was done, look again", b.ID)
	} else if err != nil {
		return "", err
	}
	_ = r.BD.Comment(ctx, b.ID, "", why)
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadParked, Detail: oneLine(why, 120)})
	return b.ID + " is parked: nothing works on it until you send it to the planner.", nil
}

// Park sets Backlog bead id aside, for the bead as the lead saw it (seen).
func Park(ctx context.Context, r *Repo, id, seen string) (string, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if pipeline.Hash(b) != seen {
		return "", fmt.Errorf("%s: %w; nothing was done, look again", id, pipeline.ErrStale)
	}
	if err := pipeline.Replannable(b); err != nil {
		return "", fmt.Errorf("%s: %w", id, err)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	return park(ctx, r, b, s, "The lead parked it.")
}

// CancelReplan takes bead id back from the planner, and refinement leaves
// it until the lead sends it again. A replan already running still files
// its plan.
func CancelReplan(ctx context.Context, r *Repo, id string) (string, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if !b.Has(beads.Replan) {
		return "", fmt.Errorf("%s is not with the planner", id)
	}
	if err := r.BD.Update(ctx, id, "", beads.Update{Remove: []string{beads.Replan, pipeline.RefineSent}, Add: []string{beads.SetAside}}); err != nil {
		return "", err
	}
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.ReplanEnded, Detail: "taken back"})
	return id + " is back with you; a replan already running still files its plan.", nil
}
