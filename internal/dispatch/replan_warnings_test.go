package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// planWarningStore is a bead store whose comments, creates and lint answer as
// set.
type planWarningStore struct {
	*memBeadStore
	commentErr, fileErr error
	lint                string
}

func (s planWarningStore) Comment(context.Context, string, string, string) error { return s.commentErr }
func (s planWarningStore) Lint(context.Context, string) string                   { return s.lint }
func (s planWarningStore) File(ctx context.Context, actor string, spec beads.Spec) (string, error) {
	if s.fileErr != nil {
		return "", s.fileErr
	}
	return s.memBeadStore.File(ctx, actor, spec)
}

func TestReplanLogsPlanWarnings(t *testing.T) {
	t.Parallel()
	const (
		id     = "demo-1"
		runID  = "factory-replan-warn"
		prefix = "12:00:00 demo " + id + ": run " + runID + ": "
	)
	change := readyBead("x", "Export run history")
	change.ID, change.Description = id, "You get: run history as JSON."
	epic := change
	epic.Type, epic.Size, epic.Ready = "epic", "none", false
	child := readyBead("y", "Export one run")
	child.Parent, child.Description = "x", "You get: one run as JSON."
	unclear := change
	unclear.Description = "Run history as JSON."

	for _, tt := range []struct {
		name  string
		store planWarningStore
		plan  []contract.PlannedBead
		logs  []string // whole lines, in order
		ended string
	}{
		{"no warnings", planWarningStore{}, []contract.PlannedBead{change}, nil, "replanned"},
		{"comment not saved", planWarningStore{commentErr: errors.New("comment refused\n  by the store")}, []contract.PlannedBead{change},
			[]string{prefix + id + ": record comment: comment refused by the store"}, "replanned"},
		{"spec lint", planWarningStore{lint: "demo-1: no steps\n\n  add them"}, []contract.PlannedBead{unclear},
			[]string{prefix + "demo-1: no steps add them", prefix + id + `: description does not start with "You get:"`}, "replanned"},
		{"split fails partway", planWarningStore{commentErr: errors.New("comment refused"), fileErr: errors.New("create refused")}, []contract.PlannedBead{epic, child},
			[]string{prefix + id + ": record comment: comment refused"}, `failed: its plan could not be filed: file "Export one run": create refused`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(contract.Plan{Beads: tt.plan})
			if err != nil {
				t.Fatal(err)
			}
			store := tt.store
			store.memBeadStore = newMemBeadStore(beads.Bead{ID: id, Title: "Export run history", Type: "task",
				Status: beads.StatusOpen, Labels: []string{beads.Replan}, Description: "Export run history."})
			r := NewRepo(filepath.Join(t.TempDir(), "demo"), &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:sonnet"}}})
			r.BD = store
			be := planningStartFunc{start: func(context.Context, agent.Spec) (agent.Run, error) {
				return completionRun{result: agentrun.Result{Structured: raw, SessionID: "sess-1"}}, nil
			}}
			var out strings.Builder
			sent := &fakeNotifier{}
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": be}, sent, &out)
			d.SetNow(func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) })
			d.Workspace = newFakeWorkspace(t.TempDir())

			d.replan(t.Context(), r, runID, "ws-warn", id, "claude:sonnet")

			got := slices.Collect(strings.Lines(out.String()))
			if !slices.EqualFunc(got, tt.logs, func(g, w string) bool { return g == w+"\n" }) {
				t.Errorf("logged %q, want %q", got, tt.logs)
			}
			if m := sent.messages(); len(m) != 0 {
				t.Errorf("sent %v, want no message", m)
			}
			evs, err := events.Read(events.Path(r.Path))
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(evs, func(e events.Event) bool { return e.Event == events.ReplanEnded })
			if i < 0 || evs[i].Detail != tt.ended {
				t.Errorf("events %+v, want %s with detail %q", evs, events.ReplanEnded, tt.ended)
			}
		})
	}
}
