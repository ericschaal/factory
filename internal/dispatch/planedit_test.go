package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

type interruptedPlanEdit struct {
	beadStore
}

func (s interruptedPlanEdit) BlockOn(ctx context.Context, actor, id string, deps []string) error {
	if err := s.beadStore.BlockOn(ctx, actor, id, deps); err != nil {
		return err
	}
	return errPlanResponseLost
}

func TestE2ERecoverPlanEdit(t *testing.T) {
	for _, test := range []struct {
		name       string
		directEdit bool
		questions  bool
	}{
		{name: "restart after a dependency write"},
		{name: "restart while answering a question", questions: true},
		{name: "direct spec edit causes a conflict", directEdit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := exec.LookPath("git"); err != nil {
				t.Skip("git not installed")
			}
			h := newHarness(t, 1, false)
			original := readyBead("old", "Old spec")
			if test.questions {
				original = asking("old", "Old spec")
			}
			ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{
				original,
				readyBead("first", "First dependency"),
				readyBead("second", "Second dependency"),
			}})
			if err != nil {
				t.Fatal(err)
			}
			id, first, second := ids["Old spec"], ids["First dependency"], ids["Second dependency"]
			if !test.questions {
				h.refine(id)
			}
			update := readyBead("changed", "New spec")
			update.ID, update.Deps = id, []string{first, second}
			plan := contract.Plan{Beads: []contract.PlannedBead{update}}
			cli := &beads.Client{Dir: h.repo}
			h.setBD(interruptedPlanEdit{cli})
			if _, err := ApplyPlan(h.ctx, h.r, plan, "opus", "interactive"); !errors.Is(err, errPlanResponseLost) {
				t.Fatalf("interrupted apply: %v", err)
			}
			old, state, err := h.r.read(h.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(state.Planning) != len(original.Questions) {
				t.Fatalf("pending questions: %+v", state.Planning)
			}
			if old.Title != "Old spec" || !old.Has(pipeline.PlanEditPending) || state.PlanEdit == nil ||
				!slices.Equal(old.Dependencies, []beads.Dep{{DependsOn: first, Type: "blocks"}}) {
				t.Fatalf("interrupted state: title %q, labels %v, deps %v, edit %+v", old.Title, old.Labels, old.Dependencies, state.PlanEdit)
			}
			if pipeline.Queueable(old) {
				t.Fatal("automatic queue admitted a pending edit")
			}
			if _, err := Queue(h.ctx, h.r, id, ""); err == nil || !strings.Contains(err.Error(), "pending plan edit") {
				t.Fatalf("queue with pending edit: %v", err)
			}

			h.setBD(cli)
			if test.directEdit {
				if err := cli.Update(h.ctx, id, "lead", beads.Update{Add: []string{"lead-edited"}}); err != nil {
					t.Fatal(err)
				}
			}
			restarted := New(h.global, []*Repo{h.r}, nil, nil, &h.out)
			restarted.Workspace = h.ws
			t.Cleanup(restarted.Shutdown)
			restarted.tickRepo(h.ctx, h.r, &config.Control{Paused: true})
			got, state, err := h.r.read(h.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if test.directEdit {
				col := pipeline.Column(got, state, false, restarted.Now())
				card := pipeline.Board(got, col, false, restarted.Now())
				if got.Title != old.Title || !got.Has("lead-edited") || !got.Has(pipeline.PlanEditPending) ||
					!slices.Equal(got.Dependencies, old.Dependencies) ||
					col != pipeline.ColNeedsYou || !strings.Contains(card.Signal, "Plan edit conflict") || card.CanQueue {
					t.Fatalf("conflict: bead %+v, card %+v", got, card)
				}
				return
			}
			if !got.Has(beads.Ready) || len(state.Planning) != 0 {
				t.Fatalf("after restart: labels %v, questions %+v", got.Labels, state.Planning)
			}
			if got.Title != update.Title || got.Has(pipeline.PlanEditPending) || state.PlanEdit != nil ||
				len(got.Dependencies) != 2 || !slices.Contains(got.Dependencies, beads.Dep{DependsOn: first, Type: "blocks"}) ||
				!slices.Contains(got.Dependencies, beads.Dep{DependsOn: second, Type: "blocks"}) {
				t.Fatalf("after restart: title %q, labels %v, deps %v, edit %+v\n%s", got.Title, got.Labels, got.Dependencies, state.PlanEdit, h.out.String())
			}
		})
	}
}

// planEditStore is a memBeadStore that keeps blockers and revisions, which a
// pending plan edit needs.
type planEditStore struct {
	*memBeadStore
	commentErr error
}

func (s planEditStore) Comment(context.Context, string, string, string) error { return s.commentErr }

func (s planEditStore) Update(ctx context.Context, id, actor string, u beads.Update) error {
	if err := s.memBeadStore.Update(ctx, id, actor, u); err != nil {
		return err
	}
	return s.change(id, func(*beads.Bead) {})
}

func (s planEditStore) BlockOn(_ context.Context, _, id string, deps []string) error {
	return s.change(id, func(b *beads.Bead) {
		for _, dep := range deps {
			b.Dependencies = append(slices.Clone(b.Dependencies), beads.Dep{DependsOn: dep, Type: "blocks"})
		}
	})
}

// change edits bead id under a new revision.
func (s planEditStore) change(id string, edit func(*beads.Bead)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.beads[id]
	if !ok {
		return beads.ErrNotFound
	}
	rev, err := strconv.Atoi(b.Revision)
	if err != nil {
		return fmt.Errorf("revision of %s: %w", id, err)
	}
	edit(b)
	b.Revision = strconv.Itoa(rev + 1)
	return nil
}

func TestPlanEditWarnsOfUnrecordedHistory(t *testing.T) {
	t.Parallel()
	const id, dep = "demo-1", "demo-2"
	change := readyBead("x", "New spec")
	change.ID, change.Description = id, "You get: the new spec."
	blocked := change
	blocked.Deps = []string{dep}

	// Each path makes the change and returns the warnings it gave, one a line.
	apply := func(t *testing.T, r *Repo, pb contract.PlannedBead) string {
		t.Helper()
		report, err := ApplyPlan(t.Context(), r, contract.Plan{Beads: []contract.PlannedBead{pb}}, "opus", "interactive")
		if err != nil {
			t.Fatalf("ApplyPlan: %v", err)
		}
		_, warnings, _ := strings.Cut(report, "\nlint:\n")
		return warnings
	}
	paths := []struct {
		name   string
		deps   []beads.Dep
		prefix string // of each warning
		change func(t *testing.T, r *Repo) string
	}{
		{"direct change", nil, id + ": ", func(t *testing.T, r *Repo) string { return apply(t, r, change) }},
		{"change with a new dependency", []beads.Dep{{DependsOn: dep, Type: "blocks"}}, id + ": ",
			func(t *testing.T, r *Repo) string { return apply(t, r, blocked) }},
		{"interrupted change", []beads.Dep{{DependsOn: dep, Type: "blocks"}}, "12:00:00 demo " + id + ": plan edit committed, ",
			func(t *testing.T, r *Repo) string {
				store := r.BD
				r.BD = interruptedPlanEdit{store}
				if _, err := ApplyPlan(t.Context(), r, contract.Plan{Beads: []contract.PlannedBead{blocked}}, "opus", "interactive"); !errors.Is(err, errPlanResponseLost) {
					t.Fatalf("interrupted ApplyPlan: %v", err)
				}
				r.BD = store
				all, err := store.List(t.Context(), beads.StatusAll, "")
				if err != nil {
					t.Fatal(err)
				}
				var out strings.Builder
				d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)
				d.SetNow(func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) })
				d.recoverPlanEdits(t.Context(), r, all)
				return out.String()
			}},
	}
	for _, path := range paths {
		for _, failure := range []struct {
			name       string
			unwritable bool
			commentErr error
		}{
			{"nothing fails", false, nil},
			{"unwritable log", true, nil},
			{"failed comment", false, errors.New("comment refused")},
			{"unwritable log and failed comment", true, errors.New("comment refused")},
		} {
			t.Run(path.name+"/"+failure.name, func(t *testing.T) {
				t.Parallel()
				r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
				r.BD = planEditStore{commentErr: failure.commentErr, memBeadStore: newMemBeadStore(
					beads.Bead{ID: id, Title: "Old spec", Type: "task", Status: beads.StatusOpen, Revision: "1",
						Labels: []string{beads.Ready, "size:s", pipeline.Refined}},
					beads.Bead{ID: dep, Title: "Dependency", Type: "task", Status: beads.StatusOpen, Revision: "1"},
				)}
				journal := events.Path(r.Path)
				var want string
				if failure.commentErr != nil {
					want += fmt.Sprintf("%srecord comment: %v\n", path.prefix, failure.commentErr)
				}
				if failure.unwritable {
					if err := os.MkdirAll(journal, 0o755); err != nil {
						t.Fatal(err)
					}
					want += fmt.Sprintf("%srecord bead.respecced: open %s: %v\n", path.prefix, journal, syscall.EISDIR)
				}

				if got := path.change(t, r); got != want {
					t.Errorf("warnings = %q, want %q", got, want)
				}

				b, state, err := r.read(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if b.Title != change.Title || b.Description != change.Body() || b.Has(pipeline.Refined) || !slices.Equal(b.Dependencies, path.deps) {
					t.Errorf("bead = %+v, want the new spec, unrefined, with dependencies %v", b, path.deps)
				}
				if b.Has(pipeline.PlanEditPending) || state.PlanEdit != nil {
					t.Errorf("plan edit still pending: labels %v, edit %+v", b.Labels, state.PlanEdit)
				}
				if failure.unwritable {
					return
				}
				evs, err := events.Read(journal)
				if err != nil {
					t.Fatal(err)
				}
				if len(evs) != 1 || evs[0].Event != events.BeadRespecced || evs[0].Bead != id || evs[0].Title != change.Title ||
					evs[0].Detail != pipeline.Refined {
					t.Errorf("events = %+v, want one %s for %s with detail %q", evs, events.BeadRespecced, id, pipeline.Refined)
				}
			})
		}
	}
}
