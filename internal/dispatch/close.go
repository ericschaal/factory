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
	if b != nil {
		s, _, _ := pipeline.LoadState(b)
		if _, _, pending := pipeline.ClosedLeftovers(b, s); !pending {
			return nil
		}
	}
	d.cleanClosedBead(ctx, r, id)
	return nil
}

func (d *Dispatcher) cleanClosedBead(ctx context.Context, r *Repo, id string) {
	err := r.clearClosed(ctx, id)
	if err == nil || errors.Is(err, beads.ErrNotFound) {
		delete(r.pendingCleanup, id)
		return
	}
	if r.pendingCleanup == nil {
		r.pendingCleanup = make(map[string]struct{})
	}
	if _, retrying := r.pendingCleanup[id]; !retrying {
		d.logf("%s %s: will retry closed bead cleanup: %v", r.Name, id, err)
		r.pendingCleanup[id] = struct{}{}
	}
}

// Show supplies the revision missing from bd close. A bead reopened in
// the meantime must keep its new work. Unreadable state permits only
// label removal.
func (r *Repo) clearClosed(ctx context.Context, id string) error {
	b, err := r.BD.Show(ctx, id)
	if err != nil || b.Status != beads.StatusClosed {
		return err
	}
	s, _, _ := pipeline.LoadState(b)
	m, writeState, apply := pipeline.ClosedLeftovers(b, s)
	if !apply {
		return nil
	}
	u := beads.Update{
		IfStatus:   beads.StatusClosed,
		IfAssignee: beads.Ptr(b.Assignee),
		IfRevision: b.Revision,
		Remove:     m.Remove,
	}
	if writeState {
		u.State = m.State
	}
	return r.BD.Update(ctx, id, actorDispatcher, u)
}
