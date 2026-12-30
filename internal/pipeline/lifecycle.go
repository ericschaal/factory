package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// LifecycleState names the phase and the next actor. Closed is terminal.
// Later is always the deferred status, so bd's ready query also skips it;
// set-aside on top marks the lead's own Not now, which refinement leaves.
type LifecycleState string

const (
	LifecycleNew        LifecycleState = "new"        // Awaiting filing.
	LifecycleShaping    LifecycleState = "shaping"    // Awaiting refinement, possibly with a queue request.
	LifecycleShaped     LifecycleState = "shaped"     // Checked and awaiting approval or queueing.
	LifecycleLater      LifecycleState = "later"      // Deferred until selected again.
	LifecycleReplanning LifecycleState = "replanning" // With the planner.
	LifecyclePlanning   LifecycleState = "planning"   // The lead can answer questions or retry a failed plan.
	LifecycleStaged     LifecycleState = "staged"     // In the delivery pipeline.
	LifecycleTakenOver  LifecycleState = "taken-over" // Blocked while the lead owns the work.
	LifecycleHeld       LifecycleState = "held"       // Blocked until the lead answers.
	LifecycleDropping   LifecycleState = "dropping"   // Drop requested, awaiting cleanup.
	LifecycleClosed     LifecycleState = "closed"     // Finished or discarded.
)

// Lifecycle classifies a snapshot, returning a reason for illegal combinations.
func Lifecycle(in LifecycleInput) (LifecycleState, error) {
	b, s := in.Bead, in.State
	if err := validateLifecycleLabels(&b); err != nil {
		return "", err
	}
	stage := b.Stage()
	ready, refined := b.Has(beadtype.Ready), b.Has(Refined)
	replan, hold, drop := b.Has(beadtype.Replan), b.Has(beadtype.NeedsHuman), b.Has(beadtype.DropRequested)
	failed, questions := s.ReplanFailed != "", len(s.Planning) != 0
	pending := hasPending(&b, s)
	switch b.Status {
	case "":
		if ready || refined || stage != "" || pending {
			return illegalLifecycle("new beads carry no lifecycle markers")
		}
		return LifecycleNew, nil
	case beadtype.StatusClosed:
		if pending {
			return illegalLifecycle("closed beads carry no pending lifecycle markers")
		}
		return LifecycleClosed, nil
	case beadtype.StatusDeferred:
		// Refinement's writes before the table left a deferred bead its
		// queue request and sent one to the planner as it was, and a replan
		// that fails or asks leaves it deferred, so those are not refused.
		if hold || stage != "" {
			return illegalLifecycle("deferred beads are neither staged nor held")
		}
		if replan && refined {
			return illegalLifecycle("a replan cannot carry refinement's check")
		}
	case beadtype.StatusOpen, beadtype.StatusBlocked, beadtype.StatusInProgress:
		if err := validateActiveLifecycle(&b, s); err != nil {
			return "", err
		}
	default:
		return illegalLifecycle("unknown status " + b.Status)
	}

	switch {
	case drop:
		return LifecycleDropping, nil
	case hold:
		// Also with the planner: a replan asked for before the table kept
		// the bead's hold, which the lead may still answer.
		return LifecycleHeld, nil
	case replan && stage == "":
		// Also a blocked Backlog bead: a replan asked for before the table
		// kept its status.
		return LifecycleReplanning, nil
	case b.Status == beadtype.StatusBlocked:
		return LifecycleTakenOver, nil
	case stage != "":
		return LifecycleStaged, nil
	case replan:
		return LifecycleReplanning, nil
	case failed || questions:
		return LifecyclePlanning, nil
	case b.Status == beadtype.StatusDeferred:
		return LifecycleLater, nil
	case refined && ready:
		return LifecycleShaped, nil
	default:
		// Also refined without ready: a change that only takes ready off
		// keeps refinement's check.
		return LifecycleShaping, nil
	}
}

// pendingLabels are the labels of a bead that waits on someone: the planner,
// refinement, the lead or the dispatcher's drop.
var pendingLabels = []string{beadtype.Replan, RefineSent, QueueRequest, beadtype.NeedsHuman, beadtype.DropRequested, PlanEditPending}

func hasPending(b *beadtype.Bead, s State) bool {
	return slices.ContainsFunc(pendingLabels, b.Has) || s.pendingPlan()
}

func (s State) pendingPlan() bool {
	return s.ReplanFailed != "" || len(s.Planning) != 0 || s.PlanEdit != nil
}

func illegalLifecycle(reason string) (LifecycleState, error) {
	return "", fmt.Errorf("illegal lifecycle: %s", reason)
}

func validateLifecycleLabels(b *beadtype.Bead) error {
	if b.Has(beadtype.SetAside) && b.Status != beadtype.StatusDeferred {
		return fmt.Errorf("illegal lifecycle: set-aside requires deferred status")
	}
	stages := 0
	for _, label := range b.Labels {
		if strings.HasPrefix(label, "stage:") {
			stages++
		}
	}
	stage := b.Stage()
	if stages > 1 || stage != "" && !beadtype.InPipeline(stage) {
		return fmt.Errorf("illegal lifecycle: expected at most one known stage")
	}
	for _, risk := range beadtype.Risks {
		if !b.Has(beadtype.RiskLabel(risk.Name)) &&
			(b.Has(beadtype.ApprovedLabel(risk.Name)) || b.Has(beadtype.CoveredLabel(risk.Name))) {
			return fmt.Errorf("illegal lifecycle: risk settlement without its risk: %s", risk.Name)
		}
	}
	return nil
}

func validateActiveLifecycle(b *beadtype.Bead, s State) error {
	stage, hold := b.Stage(), b.Has(beadtype.NeedsHuman)
	ready, refined := b.Has(beadtype.Ready), b.Has(Refined)
	replan := b.Has(beadtype.Replan)
	failed, questions := s.ReplanFailed != "", len(s.Planning) != 0
	switch {
	case hold && b.Status != beadtype.StatusBlocked:
		return fmt.Errorf("illegal lifecycle: needs-human requires blocked status")
	case b.Status == beadtype.StatusInProgress && stage == "":
		return fmt.Errorf("illegal lifecycle: in-progress status requires a stage")
	case stage != "":
		// Refined, settled risks and refine-sent are not asked of a staged
		// bead: one that adopted a branch was never shaped, and beads queued
		// before the table carry the others; queueLifecycle asks them of a
		// bead as it enters.
		if ready || replan || b.Has(QueueRequest) || failed || questions {
			return fmt.Errorf("illegal lifecycle: a staged bead is outside planning and queueing")
		}
	case replan:
		// Ready and a hold are not refused: a replan the lead asked for
		// before the table kept them.
		if refined || failed {
			return fmt.Errorf("illegal lifecycle: a replan cannot carry refinement's check or a failure")
		}
	case failed || questions:
		// A hold is not refused: a held bead's replan may fail or ask.
		if refined && ready {
			return fmt.Errorf("illegal lifecycle: planning needs the lead before a shaped spec")
		}
	}
	return nil
}
