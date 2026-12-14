package dispatch

import (
	"context"
	"errors"

	"github.com/ericschaal/factory/internal/beads"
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
