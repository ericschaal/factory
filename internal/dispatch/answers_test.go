package dispatch

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/pipeline"
)

type failingAnswerUpdate struct {
	beadStore
	err error
}

func (s failingAnswerUpdate) Update(context.Context, string, string, beads.Update) error {
	return s.err
}

func TestAnsweredFailedUpdate(t *testing.T) {
	updateErr := errors.New("database unavailable")
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "bead moved on", err: beads.ErrGuard, want: "not waiting on you any more: answered already?"},
		{name: "update error", err: updateErr, want: updateErr.Error()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := &Repo{Path: dir, BD: failingAnswerUpdate{err: c.err}, Log: events.Open(dir, "demo")}
			b := &beads.Bead{ID: "demo-1"}
			if err := r.Log.Add(events.Event{Bead: b.ID, Event: events.Escalated, Detail: "Which option?"}); err != nil {
				t.Fatal(err)
			}
			u := beads.Update{IfStatus: beads.StatusBlocked, Status: beads.StatusOpen}
			err := answered(t.Context(), r, b, u, pipeline.State{}, "Go with A", time.Now())
			if err == nil || err.Error() != c.want {
				t.Fatalf("answered error = %v, want %q", err, c.want)
			}
			if errors.Is(c.err, updateErr) && !errors.Is(err, updateErr) {
				t.Errorf("answered did not return the original update error: %v", err)
			}
			history, err := r.answers(b.ID, pipeline.State{})
			if err != nil {
				t.Fatal(err)
			}
			if len(history) != 0 {
				t.Errorf("answer history includes failed update: %+v", history)
			}
			evs, err := events.ReadBead(events.Path(dir), b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != 1 || evs[0].Event != events.Escalated {
				t.Errorf("want only the original escalation, got %+v", evs)
			}
		})
	}
}

type answerUpdate struct {
	beadStore
	update beads.Update
}

func (s *answerUpdate) Update(_ context.Context, _, _ string, u beads.Update) error {
	s.update = u
	return nil
}

func (*answerUpdate) Comment(context.Context, string, string, string) error { return nil }

func TestAnsweredMigratesLegacyHistory(t *testing.T) {
	dir := t.TempDir()
	store := &answerUpdate{}
	r := &Repo{Path: dir, BD: store, Log: events.Open(dir, "demo")}
	b := &beads.Bead{ID: "demo-1"}
	for _, ev := range []events.Event{
		{Bead: b.ID, Event: events.Answered, Text: "Previous queue"},
		{Bead: b.ID, Event: events.BeadSelected},
		{Bead: b.ID, Event: events.Answered, Text: "Legacy answer"},
	} {
		if err := r.Log.Add(ev); err != nil {
			t.Fatal(err)
		}
	}
	s := pipeline.State{V: pipeline.StateVersion, Question: &contract.Question{ID: "2", Proposal: "I’ll go on."}}
	if err := answered(t.Context(), r, b, beads.Update{Status: beads.StatusOpen}, s, "New answer", time.Now()); err != nil {
		t.Fatal(err)
	}
	written, ok := store.update.State.(pipeline.State)
	if !ok {
		t.Fatalf("no state in guarded update: %+v", store.update)
	}
	got := written.LeadAnswers
	if len(got) != 2 || got[0].Text != "Legacy answer" || got[1].Text != "New answer" || got[1].QuestionID != "2" {
		t.Errorf("written history = %+v", got)
	}
	if store.update.IfStatus != beads.StatusBlocked || store.update.Status != beads.StatusOpen {
		t.Errorf("answer and reopen were not in the same guarded write: %+v", store.update)
	}
}

func TestAnswerLockHonorsContext(t *testing.T) {
	r := NewRepo(t.TempDir(), nil)
	hold, err := filelock.Lock(filepath.Join(runsDir(r), "answers.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() { _, err := Answer(ctx, r, "demo-1", "yes"); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want cancellation", err)
		}
	case <-time.After(150 * time.Millisecond):
		t.Error("canceled Answer still waits for the file lock")
	}
}
