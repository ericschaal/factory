package dispatch

import (
	"context"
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

// commit writes one step of a bead's pipeline: the state after w, in the
// same guarded update as u (the stage, status and claim), then w as the
// bead's comment, for people and for an older dispatcher. The update is the
// commit point: when its guard does not hold, it returns beads.ErrGuard and
// nothing is written. A comment that fails after it is logged, not retried.
// A question in w is given the id it is asked under, for its buttons.
func (d *Dispatcher) commit(ctx context.Context, r *Repo, id, actor string, s pipeline.State, w *runrec.Write, u beads.Update) error {
	return r.commit(ctx, id, actor, s, w, u, d.Now(), func(err error) {
		d.logf("%s %s: record comment (the state is written): %v", r.Name, id, err)
	})
}

// commit is Dispatcher.commit at time now; logComment hears a failed comment.
func (r *Repo) commit(ctx context.Context, id, actor string, s pipeline.State, w *runrec.Write, u beads.Update, now time.Time, logComment func(error)) error {
	if w.Question != nil {
		q := *w.Question
		q.ID = s.NextQuestionID()
		w.Question = &q
	}
	doc := w.Doc()
	u.State = pipeline.Step(s, pipeline.Event{At: now, Record: &doc})
	if err := r.BD.Update(ctx, id, actor, u); err != nil {
		return err
	}
	if r.onRecord != nil {
		r.onRecord(id, doc)
	}
	if err := r.BD.Comment(ctx, id, actor, w.String()); err != nil {
		logComment(err)
	}
	return nil
}
