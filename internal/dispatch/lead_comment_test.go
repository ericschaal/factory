package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// refusingComments is a bead store that saves everything but comments.
type refusingComments struct{ *memBeadStore }

func (refusingComments) Comment(context.Context, string, string, string) error {
	return errors.New("comment refused")
}

// A comment that fails to save after the lead's action committed is logged,
// and changes neither the action nor its reply.
func TestLeadCommentFailureIsLogged(t *testing.T) {
	const id = "sample-a"
	closeOrGo := parkOrClose
	closeOrGo.ID = "1"
	closeOrGo.Options = []contract.Option{
		{Choice: "Go on", Consequence: "it goes on"},
		{Choice: "Close it", Consequence: "nothing to build", Then: contract.ThenClose},
	}
	held := beads.Bead{Status: beads.StatusBlocked, Labels: []string{beads.NeedsHuman, "stage:implement"}}
	backlog := beads.Bead{Status: beads.StatusOpen}
	asked := pipeline.State{V: pipeline.StateVersion, Question: &closeOrGo}
	planning := pipeline.State{V: pipeline.StateVersion, Planning: []contract.Question{parkOrClose}}

	for _, tt := range []struct {
		name  string
		bead  beads.Bead
		state pipeline.State
		act   func(ctx context.Context, r *Repo, id, seen string) (string, error)
		reply string
		saved func(b *beads.Bead) bool
	}{
		{"answer", held, asked, func(ctx context.Context, r *Repo, id, _ string) (string, error) {
			return Answer(ctx, r, id, "Carry on.")
		}, "answered; back to work.", func(b *beads.Bead) bool {
			return b.Status == beads.StatusOpen && !b.Has(beads.NeedsHuman)
		}},
		{"postpone", backlog, planning, Later, "is set for later", func(b *beads.Bead) bool {
			return b.Status == beads.StatusDeferred && b.Has(beads.SetAside)
		}},
		{"close from an answer", held, asked, func(ctx context.Context, r *Repo, id, _ string) (string, error) {
			_, msg, err := Choose(ctx, r, id, closeOrGo.ID, "B")
			return msg, err
		}, "drop requested", func(b *beads.Bead) bool { return b.Has(beads.DropRequested) }},
		{"send to the planner", backlog, pipeline.State{V: pipeline.StateVersion}, func(ctx context.Context, r *Repo, id, seen string) (string, error) {
			return RequestReplan(ctx, r, id, seen, nil, "Keep it small.")
		}, "went to the planner", func(b *beads.Bead) bool { return b.Has(beads.Replan) }},
		{"close from a planner's question", backlog, planning, answerPlanner("B"),
			"drop requested", func(b *beads.Bead) bool { return b.Has(beads.DropRequested) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logged strings.Builder
			previous := log.Writer()
			log.SetOutput(&logged) // where the default slog logger writes
			t.Cleanup(func() { log.SetOutput(previous) })

			raw, err := json.Marshal(tt.state)
			if err != nil {
				t.Fatal(err)
			}
			b := tt.bead
			b.ID, b.Title, b.Type, b.Revision = id, "Export run history", "task", "1"
			b.Metadata = map[string]json.RawMessage{beads.MetaKey: raw}
			store := newMemBeadStore(b)
			path := t.TempDir()
			r := &Repo{Name: "sample", Path: path, BD: refusingComments{store}, Log: events.Open(path, "sample")}

			reply, err := tt.act(t.Context(), r, id, pipeline.Hash(&b))
			if err != nil || !strings.Contains(reply, tt.reply) {
				t.Errorf("reply = %q, %v; want %q", reply, err, tt.reply)
			}
			after, err := store.Show(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if !tt.saved(after) {
				t.Errorf("the action was not saved: status %s, labels %v", after.Status, after.Labels)
			}
			got := logged.String()
			if n := strings.Count(got, "\n"); n != 1 {
				t.Errorf("logged %d lines, want 1:\n%s", n, got)
			}
			for _, want := range []string{"WARN", "repo=sample", "bead=" + id, `error="comment refused"`} {
				if !strings.Contains(got, want) {
					t.Errorf("warning lacks %q:\n%s", want, got)
				}
			}
		})
	}
}
