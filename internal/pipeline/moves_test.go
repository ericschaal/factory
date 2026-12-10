package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func lifecycleFixture(status string, labels ...string) beadtype.Bead {
	return beadtype.Bead{Status: status, Title: "title", Description: "description",
		Design: "Out of scope: everything else", AcceptanceCriteria: "criteria",
		Labels: append([]string{"size:s"}, labels...)}
}

func replayLifecycle(in LifecycleInput, update LifecycleUpdate) LifecycleInput {
	in.Bead.Status, in.State = update.Status, update.State
	in.Bead.Labels = slices.Clone(in.Bead.Labels)
	changeLifecycleLabels(&in.Bead, update.Remove, update.Add...)
	return in
}

func TestLifecycleMatrix(t *testing.T) {
	// This is the expected action matrix, independent of the production table.
	allowed := map[LifecycleState][]MoveKind{
		LifecycleNew:        {MoveFile},
		LifecycleShaping:    {MoveGroom, MoveRefineShape, MoveRefineSend, MoveRefineDefer, MoveRefineClose, MoveQueueRequest, MoveLater, MoveReplanRequest, MoveHold, MoveDropRequest},
		LifecycleShaped:     {MoveGroom, MoveApprove, MoveQueue, MoveLater, MoveReplanRequest, MoveHold, MoveDropRequest},
		LifecycleLater:      {MoveGroom, MoveQueue, MoveRefineShape, MoveRefineSend, MoveRefineClose, MoveQueueRequest, MoveReplanRequest, MoveDropRequest},
		LifecycleReplanning: {MoveGroom, MoveReplanFail, MoveReplanCancel, MoveDropRequest},
		LifecyclePlanning:   {MoveLater, MoveReplanRequest, MoveDropRequest},
		LifecycleStaged:     {MoveHold, MoveDropRequest},
		LifecycleHeld:       {MoveAnswer, MoveTakeOver, MoveDropRequest},
		LifecycleTakenOver:  {MoveRelease, MoveDropRequest},
		LifecycleDropping:   {MoveDrop},
		LifecycleClosed:     {},
	}
	var actions []MoveKind
	for _, moves := range allowed {
		for _, move := range moves {
			if !slices.Contains(actions, move) {
				actions = append(actions, move)
			}
		}
	}
	slices.Sort(actions)
	if len(actions) != len(lifecycleRules) {
		t.Fatalf("matrix covers %d actions, table defines %d", len(actions), len(lifecycleRules))
	}

	markers := append(slices.Clone(lifecycleMarkers), beadtype.Stages...)
	for _, status := range append([]string{""}, strings.Split(beadtype.StatusAll, ",")...) {
		for mask := 0; mask < 1<<len(markers); mask++ {
			b := lifecycleFixture(status)
			for i, label := range markers {
				if mask&(1<<i) != 0 {
					b.Labels = append(b.Labels, label)
				}
			}
			for _, metadata := range []struct {
				name string
				s    State
			}{
				{"clear", State{}},
				{"failed", State{ReplanFailed: "failed"}},
				{"questions", State{Planning: []contract.Question{{}}}},
				{"failed-with-questions", State{ReplanFailed: "failed", Planning: []contract.Question{{}}}},
			} {
				name := fmt.Sprintf("%s/%04x/%s", status, mask, metadata.name)
				t.Run(name, func(t *testing.T) {
					in := LifecycleInput{Bead: b, State: metadata.s}
					phase, invalid := Lifecycle(in)
					spec := lifecycleFixture("")
					hasExit := false
					for _, kind := range actions {
						a := LifecycleAction{Kind: kind, Spec: &spec, Failure: "failed", EligibleToClose: true}
						u, err := Apply(in, a)
						wantSuccess := invalid == nil && slices.Contains(allowed[phase], kind)
						switch kind {
						case MoveApprove:
							wantSuccess = false // The matrix fixtures name no risks.
						case MoveQueue:
							wantSuccess = wantSuccess && b.Has(Refined) && b.Has(beadtype.Ready)
						case MoveTakeOver:
							wantSuccess = wantSuccess && b.Stage() != ""
						}
						if (err == nil) != wantSuccess {
							t.Errorf("%s from %s with %v: got %v, want success %t", kind, phase, b.Labels, err, wantSuccess)
						}
						if err != nil {
							continue
						}
						next := replayLifecycle(in, u)
						to, err := Lifecycle(next)
						if err != nil {
							t.Errorf("%s produced invalid state: %v", kind, err)
						}
						hasExit = hasExit || to != phase
					}
					if invalid == nil && phase != LifecycleClosed && !hasExit {
						t.Errorf("%s with %v has no exit", phase, b.Labels)
					}
				})
			}
		}
	}
}

func TestLifecycleMoves(t *testing.T) {
	riskName := beadtype.Risks[0].Name
	risk, approved, covered := beadtype.RiskLabel(riskName), beadtype.ApprovedLabel(riskName), beadtype.CoveredLabel(riskName)
	shaped := lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined)
	approvedSpec := lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk, approved)
	heldStage := lifecycleFixture(beadtype.StatusBlocked, Refined, beadtype.StageCI, beadtype.NeedsHuman)
	takenOverStage := lifecycleFixture(beadtype.StatusBlocked, Refined, beadtype.StageCI)
	for _, tc := range []struct {
		name   string
		bead   beadtype.Bead
		state  State
		action LifecycleAction
		want   LifecycleState
		keep   []string
		remove []string
	}{
		{name: "stage-requires-refined", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready), action: LifecycleAction{Kind: MoveQueue}},
		{name: "stage-requires-settled-risk", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk), action: LifecycleAction{Kind: MoveQueue}},
		{name: "approved-risk-can-enter-stage", bead: approvedSpec, action: LifecycleAction{Kind: MoveQueue}, want: LifecycleStaged, keep: []string{Refined, approved, beadtype.StageImplement}, remove: []string{beadtype.Ready}},
		{name: "covered-risk-can-enter-stage", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk, covered), action: LifecycleAction{Kind: MoveQueue}, want: LifecycleStaged, keep: []string{covered}},
		{name: "approve-checked-risk", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk), action: LifecycleAction{Kind: MoveApprove}, want: LifecycleShaped, keep: []string{risk, approved}},
		{name: "defer-clears-request", bead: lifecycleFixture(beadtype.StatusOpen, QueueRequest), action: LifecycleAction{Kind: MoveRefineDefer}, want: LifecycleLater, remove: []string{QueueRequest, beadtype.SetAside}},
		{name: "cancel-replan-defers", bead: lifecycleFixture(beadtype.StatusOpen, QueueRequest, beadtype.Replan, RefineSent), action: LifecycleAction{Kind: MoveReplanCancel}, want: LifecycleLater, remove: []string{QueueRequest, beadtype.Replan, RefineSent, beadtype.SetAside}},
		{name: "hold-sets-needs-human", bead: shaped, action: LifecycleAction{Kind: MoveHold}, want: LifecycleHeld, keep: []string{beadtype.NeedsHuman}},
		{name: "answer-releases-hold", bead: lifecycleFixture(beadtype.StatusBlocked, Refined, beadtype.StageCI, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveAnswer}, want: LifecycleStaged, keep: []string{Refined, beadtype.StageCI}, remove: []string{beadtype.NeedsHuman}},
		{name: "later-keeps-readiness-and-settlements", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk, approved, covered, QueueRequest, RefineSent), action: LifecycleAction{Kind: MoveLater}, want: LifecycleLater, keep: []string{beadtype.Ready, Refined, risk, approved, covered}, remove: []string{QueueRequest, RefineSent, beadtype.SetAside}},
		{name: "queue-approved-work-from-later", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Ready, Refined, risk, approved), action: LifecycleAction{Kind: MoveQueue}, want: LifecycleStaged, keep: []string{Refined, approved, beadtype.StageImplement}, remove: []string{beadtype.Ready}},
		{name: "later-still-requires-refined-to-queue", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Ready), action: LifecycleAction{Kind: MoveQueue}},
		{name: "take-over-keeps-stage-blocked", bead: heldStage, action: LifecycleAction{Kind: MoveTakeOver}, want: LifecycleTakenOver, keep: []string{Refined, beadtype.StageCI}, remove: []string{beadtype.NeedsHuman}},
		{name: "release-taken-over-stage", bead: takenOverStage, action: LifecycleAction{Kind: MoveRelease}, want: LifecycleStaged, keep: []string{Refined, beadtype.StageCI}},
		{name: "request-drop-while-taken-over", bead: takenOverStage, action: LifecycleAction{Kind: MoveDropRequest}, want: LifecycleDropping, keep: []string{beadtype.StageCI, beadtype.DropRequested}},
		{name: "answer-grants-risk-and-redirects-stage", bead: heldStage, action: LifecycleAction{Kind: MoveAnswer, Grants: []string{risk}, To: beadtype.StageMerge}, want: LifecycleStaged, keep: []string{risk, approved, beadtype.StageMerge}, remove: []string{beadtype.NeedsHuman, beadtype.StageCI}},
		{name: "answer-can-grant-without-redirect", bead: heldStage, action: LifecycleAction{Kind: MoveAnswer, Grants: []string{beadtype.AllowWorkflows}}, want: LifecycleStaged, keep: []string{beadtype.AllowWorkflows, beadtype.ApprovedLabel("ci-workflows"), beadtype.StageCI}, remove: []string{beadtype.NeedsHuman}},
		{name: "failed-replan-blocks-shape", bead: lifecycleFixture(beadtype.StatusOpen, QueueRequest), state: State{ReplanFailed: "failed"}, action: LifecycleAction{Kind: MoveRefineShape}},
		{name: "failed-replan-can-retry", bead: lifecycleFixture(beadtype.StatusOpen), state: State{ReplanFailed: "failed"}, action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: tc.bead, State: tc.state}
			u, err := Apply(in, tc.action)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("expected refusal, got %+v", u)
				}
				if tc.state.ReplanFailed != "" && !strings.Contains(err.Error(), "from planning") {
					t.Errorf("expected failed replan to prevent starting the move, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			next := replayLifecycle(in, u)
			if phase, err := Lifecycle(next); err != nil || phase != tc.want {
				t.Fatalf("got %s (%v), want %s", phase, err, tc.want)
			}
			for _, l := range tc.keep {
				if !next.Bead.Has(l) {
					t.Errorf("missing %s in %v", l, next.Bead.Labels)
				}
			}
			for _, l := range tc.remove {
				if next.Bead.Has(l) {
					t.Errorf("unexpected %s in %v", l, next.Bead.Labels)
				}
			}
		})
	}
}

func TestLifecycleGroomInvalidatesChecks(t *testing.T) {
	for _, r := range beadtype.Risks {
		risk, approved := beadtype.RiskLabel(r.Name), beadtype.ApprovedLabel(r.Name)
		b := lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk, approved)
		for _, tc := range []struct {
			name   string
			change func(*beadtype.Bead)
		}{
			{"title", func(b *beadtype.Bead) { b.Title += " changed" }},
			{"description", func(b *beadtype.Bead) { b.Description += " changed" }},
			{"design", func(b *beadtype.Bead) { b.Design += " changed" }},
			{"criteria", func(b *beadtype.Bead) { b.AcceptanceCriteria += " changed" }},
			{"size", func(b *beadtype.Bead) { b.Labels[0] = "size:m" }},
			{"remove-risk", func(b *beadtype.Bead) { b.Labels = []string{"size:s", beadtype.Ready} }},
		} {
			t.Run(r.Name+"/"+tc.name, func(t *testing.T) {
				spec := lifecycleFixture("", beadtype.Ready, risk)
				tc.change(&spec)
				u, err := Apply(LifecycleInput{Bead: b}, LifecycleAction{Kind: MoveGroom, Spec: &spec})
				if err != nil {
					t.Fatal(err)
				}
				for _, l := range []string{Refined, approved} {
					if !slices.Contains(u.Remove, l) {
						t.Errorf("expected removal of %s, got %v", l, u.Remove)
					}
				}
			})
		}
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
		{"deferred-queue-request", beadtype.StatusDeferred, []string{QueueRequest}},
		{"multiple-stages", beadtype.StatusOpen, []string{Refined, beadtype.StageImplement, beadtype.StageCI}},
		{"unknown-stage", beadtype.StatusOpen, []string{Refined, "stage:unknown"}},
		{"unrefined-stage", beadtype.StatusOpen, []string{beadtype.StageImplement}},
		{"unapproved-stage", beadtype.StatusOpen, []string{Refined, beadtype.StageImplement, beadtype.RiskLabel(r)}},
		{"approval-without-risk", beadtype.StatusOpen, []string{beadtype.ApprovedLabel(r)}},
		{"coverage-without-risk", beadtype.StatusOpen, []string{beadtype.CoveredLabel(r)}},
		{"blocked-without-hold-or-stage", beadtype.StatusBlocked, nil},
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
