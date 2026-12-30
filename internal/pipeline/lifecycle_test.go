package pipeline

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestLifecycleTerminalStatuses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bead  beadtype.Bead
		state State
		want  LifecycleState
	}{
		{name: "merged", bead: lifecycleFixture(beadtype.StatusClosed, beadtype.StageMerge, Refined), want: LifecycleClosed},
		{name: "closed-ready", bead: lifecycleFixture(beadtype.StatusClosed, beadtype.Ready), want: LifecycleClosed},
		{name: "closed-hold", bead: lifecycleFixture(beadtype.StatusClosed, beadtype.NeedsHuman)},
		{name: "closed-drop-request", bead: lifecycleFixture(beadtype.StatusClosed, beadtype.DropRequested)},
		{name: "closed-replan", bead: lifecycleFixture(beadtype.StatusClosed, beadtype.Replan)},
		{name: "closed-refine-sent", bead: lifecycleFixture(beadtype.StatusClosed, RefineSent)},
		{name: "closed-queue-request", bead: lifecycleFixture(beadtype.StatusClosed, QueueRequest)},
		{name: "closed-replan-failed", bead: lifecycleFixture(beadtype.StatusClosed), state: State{ReplanFailed: "failed"}},
		{name: "closed-planning", bead: lifecycleFixture(beadtype.StatusClosed), state: State{Planning: []contract.Question{{}}}},
		{name: "new-staged", bead: lifecycleFixture("", beadtype.StageMerge)},
		{name: "new-refined", bead: lifecycleFixture("", Refined)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Lifecycle(LifecycleInput{Bead: tc.bead, State: tc.state})
			if tc.want == "" {
				if got != "" || err == nil || !strings.HasPrefix(err.Error(), "illegal lifecycle: ") {
					t.Fatalf("Lifecycle = %q, %v; want an illegal lifecycle error", got, err)
				}
				return
			}
			if got != tc.want || err != nil {
				t.Fatalf("Lifecycle = %q, %v; want %q with no error", got, err, tc.want)
			}
		})
	}
}

func TestLifecycleIllegal(t *testing.T) {
	r := beadtype.Risks[0].Name
	for _, tc := range []struct {
		name, status string
		labels       []string
	}{
		{"unknown-status", "unknown", nil},
		{"legacy-later", beadtype.StatusOpen, []string{beadtype.SetAside}},
		{"deferred-hold", beadtype.StatusDeferred, []string{beadtype.NeedsHuman}},
		{"deferred-stage", beadtype.StatusDeferred, []string{Refined, beadtype.StageImplement}},
		{"multiple-stages", beadtype.StatusOpen, []string{Refined, beadtype.StageImplement, beadtype.StageCI}},
		{"unknown-stage", beadtype.StatusOpen, []string{Refined, "stage:unknown"}},
		{"ready-stage", beadtype.StatusOpen, []string{Refined, beadtype.Ready, beadtype.StageImplement}},
		{"approval-without-risk", beadtype.StatusOpen, []string{beadtype.ApprovedLabel(r)}},
		{"coverage-without-risk", beadtype.StatusOpen, []string{beadtype.CoveredLabel(r)}},
		{"refined-replan", beadtype.StatusDeferred, []string{Refined, beadtype.Replan}},
		{"open-with-hold", beadtype.StatusOpen, []string{beadtype.NeedsHuman}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: lifecycleFixture(tc.status, tc.labels...)}
			if phase, err := Lifecycle(in); err == nil || phase != "" || !strings.HasPrefix(err.Error(), "illegal lifecycle: ") {
				t.Fatalf("got %q, %v, want an illegal lifecycle reason", phase, err)
			}
		})
	}
}
