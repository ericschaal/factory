package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// state is the bead's pipeline state, as stored on it. A bead the
// dispatcher has not written yet has none: its state is empty. b must come
// from a list or show made just now.
func (r *Repo) state(_ context.Context, b *beads.Bead) (pipeline.State, error) {
	s, _, err := pipeline.LoadState(b)
	return s, err
}

// MigrateState stores the state of every bead that is not closed and has
// none yet, replayed from its run records and the lead's comments, for beads
// from before the state was stored. Run it once, with the dispatcher
// stopped. It returns the beads it wrote.
func MigrateState(ctx context.Context, r *Repo) ([]string, error) {
	bs, err := r.BD.List(ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		return nil, err
	}
	var done []string
	for i := range bs {
		b := &bs[i]
		if _, ok, _ := pipeline.LoadState(b); ok || b.CommentCount == 0 {
			continue
		}
		h, err := r.BD.History(ctx, b.ID)
		if err != nil {
			return done, err
		}
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{State: pipeline.Fold(h)}); err != nil {
			return done, fmt.Errorf("%s: %w", b.ID, err)
		}
		done = append(done, b.ID)
	}
	return done, nil
}

// commit writes one step of a bead's pipeline: the state after w, in the
// same guarded update as u (the stage, status and claim), then w as the
// bead's comment, for people and for an older dispatcher. The update is the
// commit point: when its guard does not hold, it returns beads.ErrGuard and
// nothing is written. A comment that fails after it is logged, not retried.
func (d *Dispatcher) commit(ctx context.Context, r *Repo, id, actor string, s pipeline.State, w runrec.Write, u beads.Update) error {
	return r.commit(ctx, id, actor, s, w, u, d.Now(), func(err error) {
		d.logf("%s %s: record comment (the state is written): %v", r.Name, id, err)
	})
}

// commit is Dispatcher.commit at time now; logComment hears a failed comment.
func (r *Repo) commit(ctx context.Context, id, actor string, s pipeline.State, w runrec.Write, u beads.Update, now time.Time, logComment func(error)) error {
	doc := w.Doc()
	u.State = pipeline.Step(s, pipeline.Event{At: now, Record: &doc})
	if err := r.BD.Update(ctx, id, actor, u); err != nil {
		return err
	}
	if err := r.BD.Comment(ctx, id, actor, w.String()); err != nil {
		logComment(err)
	}
	return nil
}
