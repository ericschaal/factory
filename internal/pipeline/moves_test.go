package pipeline

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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

// backToShaping says whether bead b, with state s, is in Shaping once open
// without its stages, refinement's check and settled risks.
func backToShaping(b beadtype.Bead, s State) bool {
	b.Status = beadtype.StatusOpen
	b.Labels = slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool {
		return strings.HasPrefix(l, "stage:") || l == Refined || slices.Contains(beadtype.Settled(), l)
	})
	phase, err := Lifecycle(LifecycleInput{Bead: b, State: s})
	return err == nil && phase == LifecycleShaping
}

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

func TestLifecycleMatrix(t *testing.T) {
	// This is the expected action matrix, independent of the production table.
	allowed := map[LifecycleState][]MoveKind{
		LifecycleNew:        {MoveFile},
		LifecycleShaping:    {MoveChange, MoveRefineShape, MoveRefineSend, MoveRefineDefer, MoveRefineClose, MoveLeadQueue, MoveQueueRequest, MoveLater, MoveReplanRequest, MoveDropRequest},
		LifecycleShaped:     {MoveChange, MoveApprove, MoveQueue, MoveLeadQueue, MoveLater, MoveReplanRequest, MoveDropRequest},
		LifecycleLater:      {MoveChange, MoveQueue, MoveLeadQueue, MoveRefineShape, MoveRefineSend, MoveRefineClose, MoveQueueRequest, MoveLater, MoveReplanRequest, MoveDropRequest},
		LifecycleReplanning: {MoveChange, MoveReplanFail, MoveReplanCancel, MoveDropRequest},
		LifecyclePlanning:   {MoveChange, MoveLater, MoveReplanRequest, MoveDropRequest},
		LifecycleStaged:     {MoveAdvance, MoveEscalate, MoveHandUp, MoveRelease, MoveReshape, MoveUnready, MoveDropRequest},
		LifecycleHeld:       {MoveAnswer, MoveTakeOver, MoveLater, MoveReplanRequest, MoveReplanFail, MoveReplanCancel, MoveDropRequest},
		LifecycleTakenOver:  {MoveLater, MoveReplanRequest, MoveDropRequest},
		LifecycleDropping:   {MoveDropRequest},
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
						switch kind {
						case MoveAdvance, MoveHandUp:
							a.From, a.To = b.Stage(), beadtype.StageCI
						}
						u, err := Apply(in, a)
						wantSuccess := invalid == nil && slices.Contains(allowed[phase], kind)
						switch kind {
						case MoveApprove:
							wantSuccess = false // The matrix fixtures name no risks.
						case MoveQueue, MoveLeadQueue:
							wantSuccess = wantSuccess && b.Has(Refined) && b.Has(beadtype.Ready)
						case MoveRefineShape, MoveRefineSend, MoveRefineClose:
							wantSuccess = wantSuccess && !b.Has(beadtype.SetAside)
						case MoveLater, MoveReplanRequest:
							wantSuccess = wantSuccess && (status != beadtype.StatusBlocked || b.Stage() == "")
						case MoveReplanFail:
							wantSuccess = wantSuccess && b.Has(beadtype.Replan)
						case MoveReplanCancel:
							wantSuccess = wantSuccess && b.Has(beadtype.Replan) && (status != beadtype.StatusBlocked || b.Stage() == "")
						case MoveEscalate, MoveRelease:
							wantSuccess = (wantSuccess || invalid != nil) &&
								(status == beadtype.StatusOpen || status == beadtype.StatusInProgress) && Dispatchable(&b)
						case MoveReshape, MoveUnready:
							// Also a way out of an illegal state, to Shaping only.
							wantSuccess = (wantSuccess || invalid != nil && status != beadtype.StatusClosed) &&
								backToShaping(b, metadata.s) && b.Stage() != ""
							if kind == MoveUnready {
								wantSuccess = wantSuccess && status == beadtype.StatusOpen && b.Stage() == beadtype.StageImplement
							}
						case MoveDropRequest:
							// The way out of an illegal state too.
							wantSuccess = wantSuccess || invalid != nil && status != "" && status != beadtype.StatusClosed
						}
						if (err == nil) != wantSuccess {
							t.Errorf("%s from %s with %v: got %v, want success %t", kind, phase, b.Labels, err, wantSuccess)
						}
						if err != nil || invalid != nil {
							continue
						}
						next := replayLifecycle(in, u)
						to, err := Lifecycle(next)
						if err != nil {
							t.Errorf("%s produced invalid state: %v", kind, err)
						}
						hasExit = hasExit || to != phase
					}
					if phase == LifecycleDropping {
						checkDropCompletion(t, in)
						hasExit = true
					}
					if invalid == nil && phase != LifecycleClosed && !hasExit {
						t.Errorf("%s with %v has no exit", phase, b.Labels)
					}
				})
			}
		}
	}
}

func checkDropCompletion(t *testing.T, in LifecycleInput) {
	t.Helper()
	in.Bead.Status, in.Bead.CloseReason = beadtype.StatusClosed, DroppedReason(LeadDrop)
	if u, _, apply := ClosedLeftovers(&in.Bead, in.State); apply {
		in = replayLifecycle(in, u)
	}
	if phase, err := Lifecycle(in); err != nil || phase != LifecycleClosed || len(DropLabels(&in.Bead)) != 0 {
		t.Errorf("drop ended in %q with labels %v: %v", phase, in.Bead.Labels, err)
	}
	if _, _, again := ClosedLeftovers(&in.Bead, in.State); again {
		t.Error("drop still needs cleanup after close")
	}
}

func TestLifecycleMoves(t *testing.T) {
	riskName := beadtype.Risks[0].Name
	risk, approved, covered := beadtype.RiskLabel(riskName), beadtype.ApprovedLabel(riskName), beadtype.CoveredLabel(riskName)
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
		// illegal: the move succeeds on a snapshot Lifecycle refuses.
		illegal bool
	}{
		{name: "stage-requires-refined", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready), action: LifecycleAction{Kind: MoveQueue}},
		{name: "stage-requires-settled-risk", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk), action: LifecycleAction{Kind: MoveQueue}},
		{name: "approved-risk-can-enter-stage", bead: approvedSpec, action: LifecycleAction{Kind: MoveQueue}, want: LifecycleStaged, keep: []string{Refined, approved, beadtype.StageImplement}, remove: []string{beadtype.Ready}},
		{name: "covered-risk-can-enter-stage", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk, covered), action: LifecycleAction{Kind: MoveQueue}, want: LifecycleStaged, keep: []string{covered}},
		{name: "approve-checked-risk", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk), action: LifecycleAction{Kind: MoveApprove}, want: LifecycleShaped, keep: []string{risk, approved}},
		{name: "defer-clears-request", bead: lifecycleFixture(beadtype.StatusOpen, QueueRequest), action: LifecycleAction{Kind: MoveRefineDefer}, want: LifecycleLater, remove: []string{QueueRequest, beadtype.SetAside}},
		{name: "cancel-replan-defers", bead: lifecycleFixture(beadtype.StatusOpen, QueueRequest, beadtype.Replan, RefineSent), action: LifecycleAction{Kind: MoveReplanCancel}, want: LifecycleLater, keep: []string{beadtype.SetAside}, remove: []string{QueueRequest, beadtype.Replan, RefineSent}},
		{name: "answer-releases-hold", bead: lifecycleFixture(beadtype.StatusBlocked, Refined, beadtype.StageCI, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveAnswer}, want: LifecycleStaged, keep: []string{Refined, beadtype.StageCI}, remove: []string{beadtype.NeedsHuman}},
		{name: "later-keeps-readiness-and-settlements", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk, approved, covered, QueueRequest, RefineSent), action: LifecycleAction{Kind: MoveLater}, want: LifecycleLater, keep: []string{beadtype.Ready, Refined, risk, approved, covered, beadtype.SetAside}, remove: []string{QueueRequest, RefineSent}},
		{name: "later-on-a-deferred-bead-sets-it-aside", bead: lifecycleFixture(beadtype.StatusDeferred, QueueRequest), action: LifecycleAction{Kind: MoveLater}, want: LifecycleLater, keep: []string{beadtype.SetAside}, remove: []string{QueueRequest}},
		{name: "later-unshapes-a-request-with-an-unseen-risk", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk, QueueRequest), action: LifecycleAction{Kind: MoveLater}, want: LifecycleLater, keep: []string{beadtype.SetAside, risk}, remove: []string{QueueRequest, Refined}},
		{name: "refinement-leaves-a-set-aside-bead", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.SetAside), action: LifecycleAction{Kind: MoveRefineShape}},
		{name: "lead-queue-approves-its-risks", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined, risk), action: LifecycleAction{Kind: MoveLeadQueue}, want: LifecycleStaged, keep: []string{Refined, risk, approved, beadtype.StageImplement}, remove: []string{beadtype.Ready}},
		{name: "lead-queue-from-set-aside", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Ready, Refined, beadtype.SetAside), action: LifecycleAction{Kind: MoveLeadQueue}, want: LifecycleStaged, keep: []string{beadtype.StageImplement}, remove: []string{beadtype.Ready, beadtype.SetAside}},
		{name: "lead-queue-adopts-an-unshaped-branch", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, beadtype.AdoptLabel("feat/x")), action: LifecycleAction{Kind: MoveLeadQueue}, want: LifecycleStaged, keep: []string{beadtype.StageCI}, remove: []string{beadtype.Ready, beadtype.AdoptLabel("feat/x")}},
		{name: "lead-queue-requires-refined", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready), action: LifecycleAction{Kind: MoveLeadQueue}},
		{name: "queue-request-from-set-aside", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Ready, Refined, risk, approved, beadtype.SetAside), action: LifecycleAction{Kind: MoveQueueRequest}, want: LifecycleShaping, keep: []string{QueueRequest, beadtype.Ready}, remove: []string{beadtype.SetAside, Refined, approved}},
		{name: "queue-request-below-the-bar-is-unready", bead: beadtype.Bead{Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready}}, action: LifecycleAction{Kind: MoveQueueRequest}, want: LifecycleShaping, keep: []string{QueueRequest}, remove: []string{beadtype.Ready}},
		{name: "replan-request-from-set-aside", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.SetAside), action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}, remove: []string{beadtype.SetAside}},
		{name: "cancel-a-replan-refinement-sent-from-later", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Replan, RefineSent), action: LifecycleAction{Kind: MoveReplanCancel}, want: LifecycleLater, keep: []string{beadtype.SetAside}, remove: []string{beadtype.Replan, RefineSent}},
		{name: "later-parks-a-held-backlog-bead", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveLater}, want: LifecycleLater, keep: []string{beadtype.SetAside}, remove: []string{beadtype.NeedsHuman}},
		{name: "later-leaves-a-held-staged-bead", bead: heldStage, action: LifecycleAction{Kind: MoveLater}},
		{name: "later-leaves-a-held-claimed-bead", bead: beadtype.Bead{Status: beadtype.StatusBlocked, Assignee: "run-1", Labels: []string{beadtype.NeedsHuman}}, action: LifecycleAction{Kind: MoveLater}},
		{name: "later-parks-a-taken-over-backlog-bead", bead: lifecycleFixture(beadtype.StatusBlocked), action: LifecycleAction{Kind: MoveLater}, want: LifecycleLater, keep: []string{beadtype.SetAside}},
		{name: "later-leaves-a-taken-over-stage", bead: takenOverStage, action: LifecycleAction{Kind: MoveLater}},
		{name: "replan-a-taken-over-backlog-bead", bead: lifecycleFixture(beadtype.StatusBlocked), action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}},
		{name: "replan-leaves-a-taken-over-stage", bead: takenOverStage, action: LifecycleAction{Kind: MoveReplanRequest}},
		{name: "replan-a-held-backlog-bead", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}, remove: []string{beadtype.NeedsHuman}},
		{name: "replan-leaves-a-held-staged-bead", bead: heldStage, action: LifecycleAction{Kind: MoveReplanRequest}},
		{name: "cancel-a-replan-asked-for-on-a-held-bead", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.Replan, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveReplanCancel}, want: LifecycleLater, keep: []string{beadtype.SetAside}, remove: []string{beadtype.Replan, beadtype.NeedsHuman}},
		{name: "answer-a-held-bead-with-the-planner", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.Replan, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveAnswer}, want: LifecycleReplanning, keep: []string{beadtype.Replan}, remove: []string{beadtype.NeedsHuman}},
		{name: "take-over-a-held-bead-with-the-planner", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.Replan, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveTakeOver}, want: LifecycleReplanning, keep: []string{beadtype.Replan}, remove: []string{beadtype.NeedsHuman}},
		{name: "fail-a-replan-asked-for-on-a-held-bead", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.Replan, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveReplanFail, Failure: "no plan"}, want: LifecycleHeld, keep: []string{beadtype.NeedsHuman}, remove: []string{beadtype.Replan}},
		{name: "fail-needs-a-replan-on-a-held-bead", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveReplanFail, Failure: "no plan"}},
		{name: "cancel-needs-a-replan-on-a-held-bead", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveReplanCancel}},
		{name: "later-on-refined-without-ready", bead: lifecycleFixture(beadtype.StatusOpen, Refined), action: LifecycleAction{Kind: MoveLater}, want: LifecycleLater, keep: []string{beadtype.SetAside, Refined}},
		{name: "replan-refined-without-ready", bead: lifecycleFixture(beadtype.StatusOpen, Refined), action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}, remove: []string{Refined}},
		{name: "approve-needs-ready", bead: lifecycleFixture(beadtype.StatusOpen, Refined, risk), action: LifecycleAction{Kind: MoveApprove}},
		{name: "queue-needs-ready", bead: lifecycleFixture(beadtype.StatusOpen, Refined), action: LifecycleAction{Kind: MoveQueue}},
		{name: "lead-queue-needs-ready", bead: lifecycleFixture(beadtype.StatusOpen, Refined), action: LifecycleAction{Kind: MoveLeadQueue}},
		{name: "take-over-without-a-stage", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.NeedsHuman), action: LifecycleAction{Kind: MoveTakeOver}, want: LifecycleTakenOver, remove: []string{beadtype.NeedsHuman}},
		{name: "cancel-a-ready-replan-sent-from-later", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Ready, beadtype.Replan), action: LifecycleAction{Kind: MoveReplanCancel}, want: LifecycleLater, keep: []string{beadtype.SetAside, beadtype.Ready}, remove: []string{beadtype.Replan}},
		{name: "retry-a-replan-that-failed-in-later", bead: lifecycleFixture(beadtype.StatusDeferred, RefineSent), state: State{ReplanFailed: "failed"}, action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}, remove: []string{RefineSent}},
		{name: "answer-questions-asked-in-later", bead: lifecycleFixture(beadtype.StatusDeferred), state: State{Planning: []contract.Question{{}}}, action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}},
		{name: "drop-request-again", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.DropRequested), action: LifecycleAction{Kind: MoveDropRequest}, want: LifecycleDropping, keep: []string{beadtype.DropRequested}},
		{name: "drop-request-is-the-way-out-of-an-illegal-state", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), action: LifecycleAction{Kind: MoveDropRequest}, illegal: true, keep: []string{beadtype.DropRequested}},
		{name: "queue-approved-work-from-later", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Ready, Refined, risk, approved), action: LifecycleAction{Kind: MoveQueue}, want: LifecycleStaged, keep: []string{Refined, approved, beadtype.StageImplement}, remove: []string{beadtype.Ready}},
		{name: "later-still-requires-refined-to-queue", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.Ready), action: LifecycleAction{Kind: MoveQueue}},
		{name: "take-over-keeps-stage-blocked", bead: heldStage, action: LifecycleAction{Kind: MoveTakeOver}, want: LifecycleTakenOver, keep: []string{Refined, beadtype.StageCI}, remove: []string{beadtype.NeedsHuman}},
		{name: "request-drop-while-taken-over", bead: takenOverStage, action: LifecycleAction{Kind: MoveDropRequest}, want: LifecycleDropping, keep: []string{beadtype.StageCI, beadtype.DropRequested}},
		{name: "answer-grants-risk-and-redirects-stage", bead: heldStage, action: LifecycleAction{Kind: MoveAnswer, Grants: []string{risk}, To: beadtype.StageMerge}, want: LifecycleStaged, keep: []string{risk, approved, beadtype.StageMerge}, remove: []string{beadtype.NeedsHuman, beadtype.StageCI}},
		{name: "answer-can-grant-without-redirect", bead: heldStage, action: LifecycleAction{Kind: MoveAnswer, Grants: []string{beadtype.AllowWorkflows}}, want: LifecycleStaged, keep: []string{beadtype.AllowWorkflows, beadtype.ApprovedLabel("ci-workflows"), beadtype.StageCI}, remove: []string{beadtype.NeedsHuman}},
		{name: "reshape-a-run-back-to-shaping", bead: lifecycleFixture(beadtype.StatusInProgress, Refined, risk, approved, beadtype.StageImplement), action: LifecycleAction{Kind: MoveReshape}, want: LifecycleShaping, keep: []string{risk}, remove: []string{beadtype.StageImplement, Refined, approved}},
		{name: "reshape-from-changes", bead: lifecycleFixture(beadtype.StatusInProgress, Refined, beadtype.StageChanges), action: LifecycleAction{Kind: MoveReshape}, want: LifecycleShaping, remove: []string{beadtype.StageChanges, Refined}},
		{name: "reshape-needs-a-stage", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined), action: LifecycleAction{Kind: MoveReshape}},
		{name: "reshape-out-of-a-ready-stage", bead: lifecycleFixture(beadtype.StatusInProgress, beadtype.Ready, Refined, risk, approved, beadtype.StageImplement), action: LifecycleAction{Kind: MoveReshape}, want: LifecycleShaping, keep: []string{beadtype.Ready, risk}, remove: []string{beadtype.StageImplement, Refined, approved}},
		{name: "reshape-out-of-an-approval-without-its-risk", bead: lifecycleFixture(beadtype.StatusInProgress, Refined, approved, beadtype.StageImplement), action: LifecycleAction{Kind: MoveReshape}, want: LifecycleShaping, remove: []string{beadtype.StageImplement, Refined, approved}},
		{name: "reshape-takes-off-every-stage", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.StageChanges, beadtype.StageMerge), action: LifecycleAction{Kind: MoveReshape}, want: LifecycleShaping, remove: []string{beadtype.StageChanges, beadtype.StageMerge}},
		{name: "reshape-refuses-to-land-with-the-planner", bead: lifecycleFixture(beadtype.StatusInProgress, beadtype.Replan, beadtype.StageImplement), action: LifecycleAction{Kind: MoveReshape}},
		{name: "unready-refuses-to-land-with-the-planner", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Replan, beadtype.StageImplement), action: LifecycleAction{Kind: MoveUnready}},
		{name: "unready-refuses-to-leave-it-illegal", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.NeedsHuman, beadtype.StageImplement), action: LifecycleAction{Kind: MoveUnready}},
		{name: "unready-a-queued-dependent", bead: lifecycleFixture(beadtype.StatusOpen, Refined, risk, covered, beadtype.StageImplement), action: LifecycleAction{Kind: MoveUnready}, want: LifecycleShaping, keep: []string{risk}, remove: []string{beadtype.StageImplement, Refined, covered}},
		{name: "unready-leaves-a-claimed-dependent", bead: beadtype.Bead{Status: beadtype.StatusInProgress, Assignee: "run-1", Labels: []string{beadtype.StageImplement}}, action: LifecycleAction{Kind: MoveUnready}},
		{name: "unready-leaves-a-dependent-past-the-queue", bead: lifecycleFixture(beadtype.StatusOpen, Refined, beadtype.StageCI), action: LifecycleAction{Kind: MoveUnready}},
		{name: "failed-replan-blocks-shape", bead: lifecycleFixture(beadtype.StatusOpen, QueueRequest), state: State{ReplanFailed: "failed"}, action: LifecycleAction{Kind: MoveRefineShape}},
		{name: "failed-replan-can-retry", bead: lifecycleFixture(beadtype.StatusOpen), state: State{ReplanFailed: "failed"}, action: LifecycleAction{Kind: MoveReplanRequest}, want: LifecycleReplanning, keep: []string{beadtype.Replan}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: tc.bead, State: tc.state}
			u, err := Apply(in, tc.action)
			if tc.want == "" && !tc.illegal {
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
			if phase, err := Lifecycle(next); (err != nil) != tc.illegal || phase != tc.want {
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

func TestDeliveryTransition(t *testing.T) {
	staged := lifecycleFixture(beadtype.StatusInProgress, beadtype.StageImplement, Refined)
	handEdited := lifecycleFixture(beadtype.StatusInProgress, beadtype.StageImplement, beadtype.Replan)
	for _, tc := range []struct {
		name      string
		bead      beadtype.Bead
		action    Action
		want      LifecycleUpdate
		outcome   string
		wantError string
	}{
		{
			name: "advance", bead: staged, action: Move{From: beadtype.StageImplement, To: beadtype.StageCI},
			want:    LifecycleUpdate{Status: beadtype.StatusOpen, Remove: []string{beadtype.StageImplement}, Add: []string{beadtype.StageCI}},
			outcome: beadtype.StageCI,
		},
		{
			name: "wrong source", bead: staged, action: Move{From: beadtype.StageChanges, To: beadtype.StageCI},
			wantError: "cannot move",
		},
		{
			name: "unknown destination", bead: staged, action: Move{From: beadtype.StageImplement, To: "stage:unknown"},
			wantError: "cannot move",
		},
		{
			name: "escalate", bead: staged, action: Escalate{},
			want:    LifecycleUpdate{Status: beadtype.StatusBlocked, Add: []string{beadtype.NeedsHuman}},
			outcome: beadtype.NeedsHuman,
		},
		{
			name: "escalate after a conflicting edit", bead: handEdited, action: Escalate{},
			want:    LifecycleUpdate{Status: beadtype.StatusBlocked, Add: []string{beadtype.NeedsHuman}},
			outcome: beadtype.NeedsHuman,
		},
		{
			name: "hand up", bead: staged, action: HandUp{Stage: beadtype.StageImplement},
			want:    LifecycleUpdate{Status: beadtype.StatusOpen, Add: []string{beadtype.TierAdvanced}},
			outcome: beadtype.StageImplement,
		},
		{
			name: "unsupported action", bead: staged, action: Wait{},
			wantError: "no delivery move",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ApplyDelivery(LifecycleInput{Bead: tc.bead}, tc.action)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want %q", err, tc.wantError)
				}
				return
			}
			want := DeliveryTransition{LifecycleUpdate: tc.want, Outcome: tc.outcome}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

// The label delta of a move back to Shaping is the one its writes made
// before the table: the stage, refinement's check and every settled risk,
// carried or not, so a guarded write also takes off what came since.
func TestLifecycleBackToShapingUpdate(t *testing.T) {
	remove := func(stage string) []string { return append([]string{stage, Refined}, beadtype.Settled()...) }
	for _, tc := range []struct {
		name   string
		bead   beadtype.Bead
		action LifecycleAction
		want   LifecycleUpdate
	}{
		{name: "reshape", bead: lifecycleFixture(beadtype.StatusInProgress, Refined, beadtype.StageImplement), action: LifecycleAction{Kind: MoveReshape},
			want: LifecycleUpdate{Status: beadtype.StatusOpen, Remove: remove(beadtype.StageImplement)}},
		{name: "reshape-from-changes", bead: lifecycleFixture(beadtype.StatusInProgress, beadtype.StageChanges), action: LifecycleAction{Kind: MoveReshape},
			want: LifecycleUpdate{Status: beadtype.StatusOpen, Remove: remove(beadtype.StageChanges)}},
		{name: "unready", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.StageImplement), action: LifecycleAction{Kind: MoveUnready},
			want: LifecycleUpdate{Status: beadtype.StatusOpen, Remove: remove(beadtype.StageImplement)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Apply(LifecycleInput{Bead: tc.bead}, tc.action)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLifecycleChangeInvalidatesChecks(t *testing.T) {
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
				u, err := Apply(LifecycleInput{Bead: b}, LifecycleAction{Kind: MoveChange, Spec: &spec})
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

func TestClosedLeftovers(t *testing.T) {
	asks := State{Planning: []contract.Question{{}}, Answer: "A", PlanRounds: 1}
	closed := func(labels ...string) beadtype.Bead { return lifecycleFixture(beadtype.StatusClosed, labels...) }
	dropped := closed()
	dropped.CloseReason = DroppedReason(LeadDrop)
	paths := State{WritePaths: []string{"other.txt"}, ObservedPaths: []string{"shared.txt"}}
	for _, tc := range []struct {
		name  string
		bead  beadtype.Bead
		state State
		left  bool
		write bool // the update changes the stored state
	}{
		{name: "replan", bead: closed(beadtype.Replan), left: true},
		{name: "refine-sent", bead: closed(RefineSent), left: true},
		{name: "queue-request", bead: closed(QueueRequest), left: true},
		{name: "needs-human", bead: closed(beadtype.NeedsHuman), left: true},
		{name: "drop-requested", bead: closed(beadtype.DropRequested), left: true},
		{name: "dropped with only observed paths left", bead: dropped, state: paths, left: true, write: true},
		{name: "ordinary close keeps published paths", bead: closed(beadtype.StageMerge), state: paths},
		{name: "planning-questions", bead: closed(), state: asks, left: true, write: true},
		{name: "interrupted plan edit", bead: closed(PlanEditPending), state: State{PlanEdit: &PlanEdit{}, Answer: "A"}, left: true, write: true},
		{name: "replan-failed", bead: closed(), state: State{ReplanFailed: "no", Answer: "A"}, left: true, write: true},
		{name: "every-marker", bead: closed(pendingLabels...), state: State{Planning: asks.Planning, ReplanFailed: "no"}, left: true, write: true},
		{name: "keeps-the-rest", bead: closed(RefineSent, beadtype.Ready, Refined, beadtype.StageMerge), state: asks, left: true, write: true},
		{name: "closed-with-none", bead: closed(beadtype.Ready, Refined, beadtype.StageMerge), state: State{Answer: "A"}},
		{name: "open", bead: lifecycleFixture(beadtype.StatusOpen, RefineSent), state: asks},
		{name: "blocked", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.NeedsHuman)},
		{name: "deferred", bead: lifecycleFixture(beadtype.StatusDeferred, QueueRequest), state: State{ReplanFailed: "no"}},
		{name: "new", bead: lifecycleFixture("", beadtype.DropRequested)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: tc.bead, State: tc.state}
			u, write, left := ClosedLeftovers(&tc.bead, tc.state)
			if left != tc.left || write != tc.write {
				t.Fatalf("left = %v, write state = %v; want %v, %v", left, write, tc.left, tc.write)
			}
			if !left {
				if !reflect.DeepEqual(u, LifecycleUpdate{}) {
					t.Errorf("update = %+v, want none", u)
				}
				return
			}
			want := tc.state
			want.Planning, want.ReplanFailed, want.PlanEdit = nil, "", nil
			remove := pendingLabels
			if tc.bead.CloseReason == dropped.CloseReason {
				want.ObservedPaths = nil
				remove = nil
			}
			if !slices.Equal(u.Remove, remove) || len(u.Add) != 0 {
				t.Errorf("removes %v and adds %v, want exactly %v off", u.Remove, u.Add, remove)
			}
			if write == reflect.DeepEqual(u.State, tc.state) {
				t.Errorf("write state = %v, with state %+v from %+v", write, u.State, tc.state)
			}
			if !reflect.DeepEqual(u.State, want) {
				t.Errorf("state = %+v, want %+v", u.State, want)
			}
			next := replayLifecycle(in, u)
			kept := slices.DeleteFunc(slices.Clone(tc.bead.Labels), func(l string) bool { return slices.Contains(remove, l) })
			if !slices.Equal(next.Bead.Labels, kept) {
				t.Errorf("labels = %v, want %v", next.Bead.Labels, kept)
			}
			if phase, err := Lifecycle(next); err != nil || phase != LifecycleClosed {
				t.Errorf("Lifecycle = %q, %v; want %q", phase, err, LifecycleClosed)
			}
			if _, _, again := ClosedLeftovers(&next.Bead, next.State); again {
				t.Error("the cleared bead still has leftovers")
			}
		})
	}
}

func TestLegacyLater(t *testing.T) {
	asks := State{Planning: []contract.Question{{}}}
	for _, tc := range []struct {
		name   string
		bead   beadtype.Bead
		state  State
		old    bool
		write  bool // the update changes the stored state
		status string
		remove []string
	}{
		{name: "not-set-aside", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready)},
		{name: "the-one-encoding", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.SetAside)},
		{name: "closed", bead: lifecycleFixture(beadtype.StatusClosed, beadtype.SetAside), old: true, status: beadtype.StatusClosed, remove: []string{beadtype.SetAside}},
		{name: "closed-without-set-aside", bead: lifecycleFixture(beadtype.StatusClosed)},
		{name: "taken-back", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-keeps-its-shape", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside, beadtype.Ready, Refined), old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-with-leftovers", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside, beadtype.Replan, RefineSent, QueueRequest), old: true, write: true, status: beadtype.StatusDeferred, remove: []string{beadtype.Replan, RefineSent, QueueRequest, Refined}},
		{name: "taken-back-with-the-planner's-questions", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: asks, old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-before-its-replan-failed", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: State{ReplanFailed: "no"}, old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-with-nothing-to-clear", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: State{V: StateVersion, LeadAnswers: []contract.LeadAnswer{{Text: "kept"}}}, old: true, status: beadtype.StatusDeferred},
		{name: "taken-back-with-an-empty-question-list", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: State{V: StateVersion, Planning: []contract.Question{}}, old: true, write: true, status: beadtype.StatusDeferred},
		{name: "staged", bead: lifecycleFixture(beadtype.StatusInProgress, beadtype.SetAside, Refined, beadtype.StageImplement), old: true, status: beadtype.StatusInProgress, remove: []string{beadtype.SetAside}},
		{name: "taken-back-while-blocked", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside), old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-while-blocked-with-a-request", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside, QueueRequest, RefineSent), old: true, write: true, status: beadtype.StatusDeferred, remove: []string{QueueRequest, RefineSent}},
		{name: "blocked-and-claimed", bead: beadtype.Bead{Status: beadtype.StatusBlocked, Assignee: "run-1", Labels: []string{beadtype.SetAside, Refined, beadtype.StageCI}}, old: true, status: beadtype.StatusBlocked, remove: []string{beadtype.SetAside}},
		{name: "taken-back-while-held", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside, beadtype.NeedsHuman), state: asks, old: true, write: true, status: beadtype.StatusDeferred, remove: []string{beadtype.NeedsHuman}},
		{name: "held-at-a-stage", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside, beadtype.NeedsHuman, Refined, beadtype.StageCI), old: true, status: beadtype.StatusBlocked, remove: []string{beadtype.SetAside}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: tc.bead, State: tc.state}
			u, write, old := LegacyLater(&tc.bead, tc.state)
			if old != tc.old || write != tc.write {
				t.Fatalf("old = %v, write state = %v; want %v, %v", old, write, tc.old, tc.write)
			}
			if !old {
				if !reflect.DeepEqual(u, LifecycleUpdate{}) {
					t.Errorf("update = %+v, want none", u)
				}
				return
			}
			if write && u.State.Planning != nil {
				t.Errorf("planning = %#v, want it cleared", u.State.Planning)
			}
			if write == reflect.DeepEqual(u.State, tc.state) {
				t.Errorf("write state = %v, with state %+v from %+v", write, u.State, tc.state)
			}
			next := replayLifecycle(in, u)
			if next.Bead.Status != tc.status {
				t.Errorf("status = %s, want %s", next.Bead.Status, tc.status)
			}
			if slices.ContainsFunc(tc.remove, next.Bead.Has) || len(u.Add) != 0 {
				t.Errorf("labels %v (added %v), want none of %v and nothing added", next.Bead.Labels, u.Add, tc.remove)
			}
			if _, err := Lifecycle(next); err != nil {
				t.Errorf("migrated to an illegal state: %v", err)
			}
			if tc.status == beadtype.StatusDeferred && (!next.Bead.Has(beadtype.SetAside) || len(next.State.Planning) != 0 || next.State.ReplanFailed != "") {
				t.Errorf("migrated to %v with %d questions, want Not now's encoding", next.Bead.Labels, len(next.State.Planning))
			}
			if _, _, again := LegacyLater(&next.Bead, next.State); again {
				t.Error("the migrated bead still reads as the old encoding")
			}
		})
	}
}

func TestPlanChangeFromPlanning(t *testing.T) {
	asking := State{Planning: []contract.Question{{Ask: "Which format?"}}}
	for _, tc := range []struct {
		name      string
		state     State
		questions []contract.Question
	}{
		{name: "answered", state: asking},
		{name: "failed replan", state: State{ReplanFailed: "failed"}},
		{name: "follow-up", state: asking, questions: []contract.Question{{Ask: "Which columns?"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: lifecycleFixture(beadtype.StatusOpen), State: tc.state}
			spec := lifecycleFixture("")
			ready := len(tc.questions) == 0
			if ready {
				spec.Labels = append(spec.Labels, beadtype.Ready)
			}
			u, err := Apply(in, LifecycleAction{Kind: MoveChange, Spec: &spec, Planning: tc.questions})
			if err != nil {
				t.Fatal(err)
			}
			next := replayLifecycle(in, u)
			if next.Bead.Has(beadtype.Ready) != ready || next.State.ReplanFailed != "" ||
				!reflect.DeepEqual(next.State.Planning, tc.questions) {
				t.Fatalf("labels %v, state %+v", next.Bead.Labels, next.State)
			}
			if !ready && Column(&next.Bead, next.State, false, time.Time{}) != ColNeedsYou {
				t.Error("follow-up question should wait on the lead")
			}
		})
	}
}

func TestPlanChangeKeepsPathsForTheSameSpec(t *testing.T) {
	bead := lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined)
	state := State{WritePaths: []string{"pkg/file.go"}}
	for _, c := range []struct {
		name  string
		title string
		want  []string
	}{
		{name: "same spec", title: bead.Title, want: state.WritePaths},
		{name: "scope changed", title: "New scope"},
	} {
		t.Run(c.name, func(t *testing.T) {
			spec := bead
			spec.Title = c.title
			spec.Labels = []string{"size:s", beadtype.Ready}
			next, err := Apply(LifecycleInput{Bead: bead, State: state}, LifecycleAction{Kind: MoveChange, Spec: &spec})
			if err != nil || !slices.Equal(next.State.WritePaths, c.want) {
				t.Fatalf("paths %v, error %v, want %v", next.State.WritePaths, err, c.want)
			}
		})
	}
}
