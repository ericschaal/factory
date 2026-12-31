package dispatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// setAside sets Backlog bead b, with state s, aside for the lead
// (pipeline.MoveLater): refinement leaves it until the lead sends it to the
// planner again. why goes on the bead.
func setAside(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State, why string) (string, error) {
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveLater})
	if err != nil {
		return "", fmt.Errorf("%s: %w", b.ID, err)
	}
	u.IfAssignee, u.IfStatus, u.IfRevision, u.State = beads.Ptr(""), b.Status, b.Revision, s
	if err := r.BD.Update(ctx, b.ID, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s: %w; nothing was done, look again", b.ID, pipeline.ErrStale)
	} else if err != nil {
		return "", err
	}
	_ = r.BD.Comment(ctx, b.ID, "", why)
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadParked, Detail: pipeline.OneLine(why, 120)})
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
	return sweep(ctx, r, beads.StatusAll, beads.SetAside, func(b *beads.Bead) (bool, error) {
		return r.repairLifecycle(ctx, b.ID, b, pipeline.LegacyLater)
	})
}

// Later is the lead's Not now on bead id, for the bead as they saw it (seen;
// "" skips that check, for factory later): it waits in Later until they
// queue it or send it to the planner.
func Later(ctx context.Context, r *Repo, id, seen string) (string, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded write
	if err != nil {
		return "", err
	}
	defer unlock()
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
