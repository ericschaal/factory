package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

type editBeforeOperatorWrite struct {
	beadStore
	current beads.Bead
	reads   int
	wrote   bool
}

func (s *editBeforeOperatorWrite) Show(context.Context, string) (*beads.Bead, error) {
	s.reads++
	snapshot := s.current
	return &snapshot, nil
}

func (s *editBeforeOperatorWrite) Update(_ context.Context, _, _ string, u beads.Update) error {
	s.current.Description = "Edited directly after Factory read the approval scope"
	s.current.Revision = "3000000000000000002"
	if u.IfRevision != "" && u.IfRevision != s.current.Revision {
		return beads.ErrGuard
	}
	s.wrote = true
	return nil
}

func TestClosedCleanupRechecksBeforeWriting(t *testing.T) {
	clean := beads.Bead{ID: "sample-a", Status: beads.StatusClosed}
	pending := clean
	pending.Labels = []string{beads.DropRequested}
	reopened := pending
	reopened.Status = beads.StatusOpen
	for _, tt := range []struct {
		name     string
		snapshot *beads.Bead
		current  beads.Bead
		reads    int
		wantErr  error
	}{
		{"already clean", &clean, clean, 0, nil},
		{"reopened", &pending, reopened, 1, nil},
		{"already repaired", &pending, clean, 1, nil},
		{"edited during cleanup", &pending, pending, 1, beads.ErrGuard},
		{"no snapshot", nil, pending, 1, beads.ErrGuard},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := &editBeforeOperatorWrite{current: tt.current}
			store.current.Revision = "3000000000000000001"
			r := &Repo{BD: store}
			changed, err := r.repairLifecycle(t.Context(), clean.ID, tt.snapshot, pipeline.ClosedLeftovers)
			if !errors.Is(err, tt.wantErr) || changed || store.wrote || store.reads != tt.reads {
				t.Errorf("cleanup = %v, %v, committed %v, reads %d", changed, err, store.wrote, store.reads)
			}
		})
	}
}

func TestOperatorWriteRejectsEditBetweenCheckAndWrite(t *testing.T) {
	for _, test := range []struct {
		name   string
		labels string
		act    func(context.Context, *Repo, string, string) (string, error)
	}{
		{"approve", "ready refined size:s risk:design", Approve},
		{"queue shaped bead", "ready refined size:s", Queue},
		{"queue request", "", Queue},
		{"drop", "", Drop},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &editBeforeOperatorWrite{current: beads.Bead{
				ID: "sample-a", Title: "Review design", Description: "Original approval scope", Status: beads.StatusOpen,
				Type: "task", Priority: 2, AcceptanceCriteria: "- [ ] It works", Design: "Out of scope: docs",
				Labels: strings.Fields(test.labels), Revision: "3000000000000000001",
			}}
			path := t.TempDir()
			r := &Repo{Name: "sample", Path: path, BD: store, Log: events.Open(path, "sample")}
			if out, err := test.act(t.Context(), r, "sample-a", pipeline.Hash(&store.current)); !errors.Is(err, pipeline.ErrStale) || store.wrote {
				t.Fatalf("changed bead write: output %q, err %v, committed %v", out, err, store.wrote)
			}
		})
	}
}
