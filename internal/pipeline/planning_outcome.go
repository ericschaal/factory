package pipeline

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/ericschaal/factory/internal/agentrun"
)

// PlanningEnd is how a refinement, replan or audit round finished. The zero
// value means it has not.
type PlanningEnd string

const (
	PlanningApplied  PlanningEnd = "applied"   // the result was accepted and applied
	PlanningApplyErr PlanningEnd = "apply-err" // the result was accepted, but applying it failed
	PlanningLimit    PlanningEnd = "limit"     // the run hit a usage limit
	PlanningStartErr PlanningEnd = "start-err" // the agent could not start
	PlanningKilled   PlanningEnd = "killed"    // stopped by the timeout or shutdown
	PlanningRejected PlanningEnd = "rejected"  // no usable result
)

// PlanningTurn is what the dispatcher observed of one agent turn.
type PlanningTurn struct {
	Result   agentrun.Result
	StartErr error // the agent did not start
	CtxErr   error // the turn's context error once the turn was over
}

// AfterPlanningTurn decides whether a turn ends the round or its structured
// output goes to the round's accept step. When it does neither, err is why
// there is nothing to accept, for AfterPlanningAccept.
func AfterPlanningTurn(t PlanningTurn) (end PlanningEnd, accept bool, err error) {
	res := t.Result
	_, limited := errors.AsType[*agentrun.LimitError](res.Err)
	switch {
	case t.CtxErr != nil, errors.Is(t.StartErr, context.Canceled), errors.Is(t.StartErr, context.DeadlineExceeded):
		return PlanningKilled, false, nil
	case t.StartErr != nil:
		return PlanningStartErr, false, t.StartErr
	case limited:
		return PlanningLimit, false, res.Err
	case errors.Is(res.Err, agentrun.ErrLogRead), errors.Is(res.Err, agentrun.ErrCleanup):
		return PlanningRejected, false, res.Err
	case res.Killed:
		return PlanningKilled, false, nil
	case res.Structured == nil, errors.Is(res.Err, agentrun.ErrSessionNotFound):
		return "", false, cmp.Or(res.Err, ErrNoResult)
	default:
		return "", true, nil
	}
}

// PlanningAccept is what came of a turn that did not end the round.
type PlanningAccept struct {
	Done      bool  // the result passed validation, so writes may have been attempted
	Err       error // why it was not accepted or, when Done, not applied
	Session   string
	Repairs   int  // turns already spent after the first
	Restarted bool // the round already restarted from its brief
}

// AfterPlanningAccept decides whether the round ends or takes the returned
// repair. A round restarts from its brief at most once, and takes no other
// turn after an apply attempt, which could repeat its writes.
func AfterPlanningAccept(in PlanningAccept) (PlanningEnd, Repair) {
	if in.Done {
		if in.Err != nil {
			return PlanningApplyErr, Repair{}
		}
		return PlanningApplied, Repair{}
	}
	repair := NextRepair(in.Session, in.Repairs, in.Err)
	if repair == (Repair{}) || (repair.Fresh && in.Restarted) {
		return PlanningRejected, Repair{}
	}
	return "", repair
}

type PlanningKind string

const (
	RefineRound PlanningKind = "refine"
	ReplanRound PlanningKind = "replan"
	AuditRound  PlanningKind = "audit"
)

// PlanningFailure returns the failure to report for a completed round, if any.
func PlanningFailure(kind PlanningKind, end PlanningEnd, err error) error {
	switch end {
	case PlanningApplied:
		return nil
	case PlanningLimit:
		if kind != AuditRound {
			return nil
		}
	case PlanningKilled:
		stopped := "ran past the timeout, or the dispatcher stopped"
		switch kind {
		case RefineRound:
			return errors.New("Backlog refinement stopped: it " + stopped + ".")
		case ReplanRound:
			return errors.New("the planner " + stopped)
		case AuditRound:
			return errors.New("it " + stopped)
		}
	case PlanningStartErr:
		switch kind {
		case RefineRound:
			return fmt.Errorf("Backlog refinement could not start: %w", err)
		case ReplanRound:
			return fmt.Errorf("the planner could not start: %w", err)
		case AuditRound:
			return fmt.Errorf("could not start: %w", err)
		}
	case PlanningApplyErr:
		if kind == RefineRound {
			return errors.New("Backlog refinement could not apply all writes: " + OneLine(err.Error(), 400))
		}
	case PlanningRejected:
		switch kind {
		case RefineRound:
			return errors.New("Backlog refinement failed: " + OneLine(err.Error(), 400))
		case ReplanRound:
			return errors.New("the planner's plan did not hold: " + OneLine(err.Error(), 300))
		}
	}
	return err
}
