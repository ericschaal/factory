package dispatch

import (
	"context"
	"errors"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// closeBead returns an error only if the close itself failed. A retry of
// the cleanup must never replay a merge, a drop or a run's completion.
func (d *Dispatcher) closeBead(ctx context.Context, r *Repo, id, actor, reason string) error {
	b, err := r.BD.CloseWithResult(ctx, id, actor, reason)
	if err != nil {
		return err
	}
	d.reconcileClosed(ctx, r, id, b)
	return nil
}

// reconcileClosed reports whether it repaired the bead. After a conflict
// the next tick starts from a fresh read, never the rejected update.
func (d *Dispatcher) reconcileClosed(ctx context.Context, r *Repo, id string, snapshot *beads.Bead) bool {
	changed, err := r.repairLifecycle(ctx, id, snapshot, pipeline.ClosedLeftovers)
	if err == nil || errors.Is(err, beads.ErrNotFound) {
		delete(r.pendingCleanup, id)
		return changed
	}
	if r.pendingCleanup == nil {
		r.pendingCleanup = make(map[string]struct{})
	}
	if _, retrying := r.pendingCleanup[id]; !retrying {
		d.logf("%s %s: will retry closed bead cleanup: %v", r.Name, id, err)
		r.pendingCleanup[id] = struct{}{}
	}
	return false
}

// Recover closes interrupted by a restart, including those made outside Factory.
func (d *Dispatcher) clearClosedLeftovers(ctx context.Context) {
	for _, r := range d.Repos {
		n, err := sweep(ctx, r, beads.StatusClosed, "", func(b *beads.Bead) (bool, error) {
			return d.reconcileClosed(ctx, r, b.ID, b), nil
		})
		if err != nil {
			d.logf("%s: clearing closed beads' pending markers: %v", r.Name, err)
		}
		if n > 0 {
			d.logf("%s: cleared %d closed beads of their pending markers", r.Name, n)
		}
	}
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
		d.recordBeadEvent(r, events.Event{Bead: e.ID, Title: e.Title, Event: events.BeadClosed, Detail: "epic complete"})
	}
}

// closeOutWaiting closes out a blocked bead, waiting on the lead or held by
// them after Take it over, whose PR was merged or closed on GitHub meanwhile,
// as pipeline.WaitingPR decides.
func (d *Dispatcher) closeOutWaiting(ctx context.Context, r *Repo, blocked []beads.Bead) {
	for i := range blocked {
		b := &blocked[i]
		if !pipeline.WaitingPRStage(b.Stage()) {
			continue
		}
		s, _, err := pipeline.LoadState(b)
		if err != nil {
			d.logf("%s %s: waiting PR state: %v", r.Name, b.ID, err)
			continue
		}
		if s.PR == "" {
			continue
		}
		pr, err := r.GH.PR(ctx, s.PR)
		if err != nil {
			d.logf("%s %s: read waiting PR %s: %v", r.Name, b.ID, s.PR, err)
			continue
		}
		if a := pipeline.WaitingPR(pr); a != nil {
			d.act(ctx, r, pipeline.View{Bead: b, State: s, PR: pr}, a)
		}
	}
}
