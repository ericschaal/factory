package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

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
		d.recordBeadEvent(r, events.Event{Bead: m.ID, Title: title, Event: events.RefineMove, Run: id, Detail: detail})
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
		d.recordBeadEvent(r, events.Event{Bead: bid, Title: idea.Title, Event: events.RefineMove, Run: id, Detail: "idea: filed deferred"})
	}
	if notes := strings.TrimSpace(out.Notes); notes != "" {
		d.recordBeadEvent(r, events.Event{Event: events.RefineNotes, Run: id, Detail: pipeline.OneLine(notes, 1000)})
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
	d.recordBeadEvent(r, events.Event{Bead: m.ID, Title: cur.Title, Event: events.RefineMove, Run: run, Detail: "rate: " + pipeline.OneLine(m.Reason, 200)})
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
