package dispatch

import (
	"context"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// state is the bead's pipeline state: the one stored on it, or, for a bead
// the dispatcher has not written since it began storing state, the one its
// records fold into. b must come from a list or show made just now.
func (r *Repo) state(ctx context.Context, b *beads.Bead) (pipeline.State, error) {
	s, ok, err := pipeline.LoadState(b)
	if ok || err != nil {
		return s, err
	}
	h, err := r.history(ctx, b)
	if err != nil {
		return pipeline.State{}, err
	}
	return pipeline.Fold(h), nil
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
