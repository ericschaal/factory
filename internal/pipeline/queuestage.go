package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Dispatchable reports whether the dispatcher works on the bead: its stage
// is in the pipeline. A Backlog bead has none until it is queued.
func Dispatchable(b *beadtype.Bead) bool {
	return beadtype.InPipeline(b.Stage()) && !b.Has(PlanEditPending)
}

func activeInQueue(b *beadtype.Bead) bool {
	return Dispatchable(b) && !b.Has(beadtype.NeedsHuman)
}

// ObserveQueued reports whether to observe b this tick and whether to use GitHub for it.
func ObserveQueued(b *beadtype.Bead, fetched bool) (observe, useGitHub bool) {
	if !activeInQueue(b) {
		return false, false
	}
	if b.Stage() == beadtype.StageImplement {
		return true, false
	}
	return fetched, fetched
}

// WaitingPRStage reports whether to check a blocked bead for a PR.
func WaitingPRStage(stage string) bool {
	return stage != "" && stage != beadtype.StageImplement
}

// QueueStage is the stage queueing the Backlog bead b gives it
// (stage:implement, or stage:ci when it adopts a branch), or why it cannot
// be queued. The planner marks a bead ready when it meets the bar; the
// bead may have been edited by hand since, so what the bar asks of a bead
// is checked again here.
func QueueStage(b *beadtype.Bead) (stage string, err error) {
	var why []string
	switch {
	case b.Has(PlanEditPending):
		return "", errPlanEditPending
	case b.Type == "epic":
		return "", fmt.Errorf("it is an epic; queue its beads instead")
	case b.Stage() != "":
		return "", fmt.Errorf("it is already queued (%s)", b.Stage())
	case b.Status != beadtype.StatusOpen && b.Status != beadtype.StatusDeferred:
		return "", fmt.Errorf("it is %s", b.Status)
	case b.Assignee != "":
		return "", fmt.Errorf("%s holds it", b.Assignee)
	case b.Has(beadtype.NeedsHuman):
		return "", fmt.Errorf("it waits for your answer")
	case b.Has(beadtype.DropRequested):
		return "", fmt.Errorf("it is being dropped")
	case b.Has(beadtype.Replan):
		return "", fmt.Errorf("the planner is replanning it with your answers")
	case !b.Has(beadtype.Ready):
		return "", fmt.Errorf("it is not ready: it was filed for more planning; refine it with factory plan")
	}
	if strings.TrimSpace(b.AcceptanceCriteria) == "" {
		why = append(why, "it has no acceptance criteria")
	}
	if !strings.Contains(strings.ToLower(b.Design), "out of scope") {
		why = append(why, "its design names nothing out of scope ('Out of scope: …')")
	}
	if !b.Has("size:s") && !b.Has("size:m") {
		why = append(why, "it has no size (size:s or size:m)")
	}
	if b.Type == "bug" && !strings.Contains(strings.ToLower(b.Description), "## steps to reproduce") {
		why = append(why, "a bug needs a '## Steps to Reproduce' section")
	}
	if len(why) > 0 {
		return "", fmt.Errorf("it no longer meets the bar: %s", strings.Join(why, "; "))
	}
	if b.Adopts() != "" {
		return beadtype.StageCI, nil
	}
	return beadtype.StageImplement, nil
}

// QueueMove is what the lead's Queue it does to a Backlog bead (DecideQueue):
// it takes Stage now, or, with Request, it waits in Shaping with
// QueueRequest on it until refinement shapes it.
type QueueMove struct {
	Stage   string
	Request bool
}

// DecideQueue is what the lead's Queue it on Backlog bead b, with state s,
// does, or why it does nothing. A shaped bead (Refined), or one that adopts
// a branch, takes its stage now (QueueStage). Any other, and a shaped one in
// Later that fell below the bar, is a request: refinement shapes it first,
// so its risks wait for the lead's Approve like any shaped bead's
// (Requested). A request the lead made before refinement named a risk is
// not their yes to it: that risk waits for Approve, not a second Queue it.
func DecideQueue(b *beadtype.Bead, s State) (QueueMove, error) {
	if s.PlanEdit != nil || b.Has(PlanEditPending) {
		return QueueMove{}, errPlanEditPending
	}
	stage, err := QueueStage(b)
	later := b.Status == beadtype.StatusDeferred || b.Has(beadtype.SetAside)
	switch {
	case b.Has(QueueRequest) && b.Has(Refined) && len(beadtype.Unapproved(b.Labels)) > 0:
		return QueueMove{}, fmt.Errorf("refinement found risks you have not seen: %s; approve them to let it join the queue",
			strings.Join(beadtype.RiskWords(riskLabels(beadtype.Unapproved(b.Labels))), "; "))
	case err == nil && (b.Has(Refined) || b.Adopts() != ""):
		return QueueMove{Stage: stage}, nil
	case err != nil && (b.Has(Refined) && !later || b.Adopts() != ""):
		// Shaping a bead that adopts a branch would not queue it: only the
		// lead's Queue it adopts a branch.
		return QueueMove{}, err
	}
	if why := unrequestable(b, s); why != nil {
		return QueueMove{}, why
	}
	return QueueMove{Request: true}, nil
}

// DecideApprove is the risks the lead's Approve on bead b allows (the names
// beadtype.Unapproved gives), or why there is nothing to approve. The error
// is a predicate about the bead, for the caller to put the bead's id before.
// A bead refinement has not checked yet names no risk the lead has seen, and
// a shaped one that fell below the bar (QueueStage) could not join the queue
// with its risks approved.
func DecideApprove(b *beadtype.Bead) (risks []string, err error) {
	risks = beadtype.Unapproved(b.Labels)
	switch {
	case Unrefined(b):
		return nil, fmt.Errorf("has nothing to approve: refinement has not checked it yet; it shows in Needs you once it has")
	case b.Stage() != "":
		return nil, fmt.Errorf("has nothing to approve: it is queued already")
	case !Shaped(b):
		return nil, fmt.Errorf("has nothing to approve: it is not ready, or it waits on someone")
	case len(risks) == 0:
		return nil, fmt.Errorf("has no risk left to approve")
	}
	if _, err := QueueStage(b); err != nil {
		return nil, fmt.Errorf("cannot be approved: %w", err)
	}
	return risks, nil
}

// unrequestable says why the lead's Queue it on bead b, with state s, cannot
// wait for refinement as a request: something other than refinement must
// move it first.
func unrequestable(b *beadtype.Bead, s State) error {
	if err := Replannable(b); err != nil {
		return err
	}
	switch {
	case b.Status != beadtype.StatusOpen && b.Status != beadtype.StatusDeferred:
		return fmt.Errorf("it is %s", b.Status)
	case b.Has(beadtype.NeedsHuman):
		return fmt.Errorf("it waits for your answer")
	case b.Has(beadtype.DropRequested):
		return fmt.Errorf("it is being dropped")
	case s.ReplanFailed != "":
		return fmt.Errorf("its replan failed: %s", s.ReplanFailed)
	case len(s.Planning) > 0:
		return fmt.Errorf("the planner's questions wait for your answer")
	case b.Has(QueueRequest) && b.Status != beadtype.StatusDeferred && !b.Has(beadtype.SetAside):
		// In Later, refinement leaves it be: Queue it sends it back.
		return fmt.Errorf("you queued it already: it joins the queue once refinement shapes it")
	}
	return nil
}
