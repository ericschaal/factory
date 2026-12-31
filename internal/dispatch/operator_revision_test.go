package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

type editBeforeOperatorWrite struct {
	beadStore
	current beads.Bead
	update  beads.Update
	reads   int
	wrote   bool
	notes   []string
}

func (s *editBeforeOperatorWrite) Comment(_ context.Context, _, _, text string) error {
	s.notes = append(s.notes, text)
	return nil
}

func (s *editBeforeOperatorWrite) Show(context.Context, string) (*beads.Bead, error) {
	s.reads++
	snapshot := s.current
	return &snapshot, nil
}

func (s *editBeforeOperatorWrite) Update(_ context.Context, _, _ string, u beads.Update) error {
	s.update = u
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

// parkOrClose is a planner question whose options set the bead for later
// (A) or close it (B).
var parkOrClose = contract.Question{Proposal: "I'll set it for later.", Ask: "Later or close?",
	Options: []contract.Option{
		{Choice: "Not now", Consequence: "nothing changes", Then: contract.ThenPark},
		{Choice: "Close it", Consequence: "nothing to build", Then: contract.ThenClose},
	},
	Pick: "A", Why: "it can wait."}

// answerPlanner is the lead's answer choice to the planner's question on the bead,
// as the board sends it.
func answerPlanner(choice string) func(context.Context, *Repo, string, string) (string, error) {
	return func(ctx context.Context, r *Repo, id, seen string) (string, error) {
		return RequestReplan(ctx, r, id, seen, []pipeline.LeadAnswer{{Choice: choice}}, "")
	}
}

func TestOperatorWriteRejectsEditBetweenCheckAndWrite(t *testing.T) {
	const edited = "Edited directly after Factory read the approval scope"
	asked, err := json.Marshal(pipeline.State{V: pipeline.StateVersion, Planning: []contract.Question{parkOrClose}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		labels string
		state  json.RawMessage
		act    func(context.Context, *Repo, string, string) (string, error)
	}{
		{"approve", "ready refined size:s risk:design", nil, Approve},
		{"queue shaped bead", "ready refined size:s", nil, Queue},
		{"queue request", "", nil, Queue},
		{"drop", "", nil, Drop},
		{"later", "", nil, Later},
		{"take back", beads.Replan, nil, func(ctx context.Context, r *Repo, id, _ string) (string, error) {
			return CancelReplan(ctx, r, id)
		}},
		{"send to planner", "", nil, func(ctx context.Context, r *Repo, id, seen string) (string, error) {
			return RequestReplan(ctx, r, id, seen, nil, "")
		}},
		{"answer that sets aside", "", asked, answerPlanner("A")},
		{"answer that closes", "", asked, answerPlanner("B")},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &editBeforeOperatorWrite{current: beads.Bead{
				ID: "sample-a", Title: "Review design", Description: "Original approval scope", Status: beads.StatusOpen,
				Type: "task", Priority: 2, AcceptanceCriteria: "- [ ] It works", Design: "Out of scope: docs",
				Labels: strings.Fields(test.labels), Revision: "3000000000000000001",
			}}
			if test.state != nil {
				store.current.Metadata = map[string]json.RawMessage{beadtype.MetaKey: test.state}
			}
			path := t.TempDir()
			r := &Repo{Name: "sample", Path: path, BD: store, Log: events.Open(path, "sample")}
			snapshot := store.current
			if out, err := test.act(t.Context(), r, "sample-a", pipeline.Hash(&store.current)); !errors.Is(err, pipeline.ErrStale) || store.wrote {
				t.Fatalf("changed bead write: output %q, err %v, committed %v", out, err, store.wrote)
			}
			if u := store.update; u.IfStatus != snapshot.Status || u.IfRevision != snapshot.Revision {
				t.Errorf("write guards = (%q, %q), want (%q, %q)", u.IfStatus, u.IfRevision, snapshot.Status, snapshot.Revision)
			}
			evs, err := r.Log.Read()
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range evs {
				if e.Event == events.ReplanEnded {
					t.Errorf("replan ended on a refused write: %+v", e)
				}
			}
			if store.current.Description != edited {
				t.Errorf("description after the refused write = %q, want the edit %q", store.current.Description, edited)
			}
			if len(store.notes) != 0 {
				t.Errorf("comments on a refused write: %q, want none", store.notes)
			}
		})
	}
}
