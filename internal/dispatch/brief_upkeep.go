package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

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
		d.recordBeadEvent(r, events.Event{
			Bead: b.ID, Title: b.Title, Event: events.BeadLeveled,
			Detail: fmt.Sprintf("P%d → P%d", b.Priority, p),
		})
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
	return d.uncoverHeld(ctx, r, cur, s)
}

// uncoverHeld removes from b, read with its state s under the Backlog lock
// the caller holds, the covered marks the brief as stored now no longer
// backs (pipeline.StaleCovered), guarded on its status, logs the bead as
// uncovered and returns the marks. The brief is read under the lock too, so
// a spec written to the words the lead just saved is held against them.
func (d *Dispatcher) uncoverHeld(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State) ([]string, error) {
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
	d.recordBeadEvent(r, events.Event{
		Bead: b.ID, Title: b.Title, Event: events.BeadUncovered,
		Detail: strings.Join(risks, ", "),
	})
	return remove, nil
}
