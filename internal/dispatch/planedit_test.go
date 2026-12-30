package dispatch

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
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
				card := pipeline.Board(got, col, restarted.Now())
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
