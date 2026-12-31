package dispatch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/filelock"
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

// sweep counts successful repairs. A concurrent edit takes precedence.
func sweep(ctx context.Context, r *Repo, status, label string, repair func(*beads.Bead) (bool, error)) (int, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded writes
	if err != nil {
		return 0, err
	}
	defer unlock()
	bs, err := r.BD.List(ctx, status, label)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for i := range bs {
		changed, err := repair(&bs[i])
		if err != nil && !errors.Is(err, beads.ErrGuard) && !errors.Is(err, beads.ErrNotFound) {
			errs = append(errs, fmt.Errorf("%s: %w", bs[i].ID, err))
		}
		if changed {
			n++
		}
	}
	return n, errors.Join(errs...)
}

type repairRule func(*beads.Bead, pipeline.State) (update pipeline.LifecycleUpdate, writeState, apply bool)

// A list or close snapshot can rule out work cheaply. Only Show gives us
// the revision for a guarded write, so recheck the rule on that read.
func (r *Repo) repairLifecycle(ctx context.Context, id string, snapshot *beads.Bead, rule repairRule) (bool, error) {
	if snapshot != nil {
		s, err := r.state(ctx, snapshot)
		if err != nil && snapshot.Status != beads.StatusClosed {
			return false, err
		}
		if _, _, needed := rule(snapshot, s); !needed {
			return false, nil
		}
	}
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return false, err
	}
	s, readErr := r.state(ctx, b)
	m, writeState, apply := rule(b, s)
	if !apply {
		return false, nil
	}
	// A close may still strip labels when the metadata is unreadable.
	if readErr != nil && (writeState || b.Status != beads.StatusClosed) {
		return false, readErr
	}
	u := beads.Update{
		IfStatus: b.Status, IfAssignee: beads.Ptr(b.Assignee), IfRevision: b.Revision,
		Status: m.Status, Add: m.Add, Remove: m.Remove,
	}
	if writeState {
		u.State = m.State
	}
	err = r.BD.Update(ctx, id, actorDispatcher, u)
	return err == nil, err
}

// lifecycleMove is the update that makes move a on bead b, with state s,
// and the state after it, as the move table decides them (pipeline.Apply);
// the caller adds its guards, and its own step of the state.
func lifecycleMove(b *beads.Bead, s pipeline.State, a pipeline.LifecycleAction) (beads.Update, pipeline.State, error) {
	m, err := pipeline.Apply(pipeline.LifecycleInput{Bead: *b, State: s}, a)
	if err != nil {
		return beads.Update{}, s, err
	}
	return beads.Update{Status: m.Status, Add: m.Add, Remove: m.Remove}, m.State, nil
}

// lockBacklog takes repo r's lock on changing a Backlog bead, which the
// planner (factory beads apply, its own process), refinement and the lead's
// actions each hold from reading a bead to their last write: the later one
// waits and reads what the earlier wrote, instead of losing its revision
// guard to it, and a change of several writes or beads is not interleaved
// with another. An edit made without the lock (bd by hand) is left to the
// revision guard. Release it with unlock.
func (r *Repo) lockBacklog(ctx context.Context) (unlock func(), err error) {
	f, err := filelock.LockContext(ctx, filepath.Join(runsDir(r), "backlog.lock"))
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

// read reads bead id and its pipeline state.
func (r *Repo) read(ctx context.Context, id string) (*beads.Bead, pipeline.State, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return nil, pipeline.State{}, err
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return nil, pipeline.State{}, err
	}
	return b, s, nil
}

// commit writes one step of a bead's pipeline: the state after w, in the
// same guarded update as u (the stage, status and claim), then w as the
// bead's comment, for people. The update is the
// commit point: when its guard does not hold, it returns beads.ErrGuard and
// nothing is written. A comment that fails after it is logged, not retried.
// A question in w is given the id it is asked under, for its buttons.
func (d *Dispatcher) commit(ctx context.Context, r *Repo, id, actor string, s pipeline.State, w *runrec.Write, u beads.Update) error {
	_, err := d.step(ctx, r, id, actor, s, w, u)
	return err
}

// step is commit, returning the state it wrote, for a caller that acts on
// the bead again in the same tick: a later commit from s would undo w.
func (d *Dispatcher) step(ctx context.Context, r *Repo, id, actor string, s pipeline.State, w *runrec.Write, u beads.Update) (pipeline.State, error) {
	return r.commit(ctx, id, actor, s, w, u, d.Now(), func(err error) {
		d.logf("%s %s: record comment (the state is written): %v", r.Name, id, err)
	})
}

// commit is Dispatcher.step at time now; logComment hears a failed comment.
func (r *Repo) commit(ctx context.Context, id, actor string, s pipeline.State, w *runrec.Write, u beads.Update, now time.Time, logComment func(error)) (pipeline.State, error) {
	if w.Question != nil {
		q := *w.Question
		q.ID = s.NextQuestionID()
		w.Question = &q
	}
	doc := w.Doc()
	next := pipeline.Step(s, pipeline.Event{At: now, Record: &doc})
	u.State = next
	if err := r.BD.Update(ctx, id, actor, u); err != nil {
		return s, err
	}
	if r.onRecord != nil {
		r.onRecord(id, doc)
	}
	if err := r.BD.Comment(ctx, id, actor, w.String()); err != nil {
		logComment(err)
	}
	return next, nil
}
