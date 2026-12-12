package pipeline

import (
	"context"
	"errors"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// Exit is how a run's process ended, as the supervisor saw it.
type Exit struct {
	Result   agentrun.Result
	HasJob   bool // the dispatcher has the job needed to validate a result
	Resumed  bool // this turn started with a session from a previous run
	TimedOut bool // killed at the run timeout
	Lost     bool // the dispatcher restarted or stopped while it ran
	// Infra: the container runtime failed to run the agent (InfraExit), the
	// factory's fault, not the run's.
	Infra bool
}

// Outcomes of a finished process.
const (
	CheckResult  = "check-result"  // check the job contract before moving the bead
	ClaimLost    = "claim-lost"    // the run no longer owns the bead
	Failed       = "failed"        // no outcome: crash or timeout
	Interrupted  = "interrupted"   // no outcome, not the run's fault: limit or restart
	ResumeFailed = "resume-failed" // the author's session was gone; start fresh
)

// Failure is the record for a crash, timeout or rejected result.
type Failure struct {
	Mode     string
	Count    int
	Escalate bool
}

// NextFailure counts consecutive failures at this stage. An interruption
// preserves the count, while progress or a lead's answer resets it.
func NextFailure(s State, timedOut bool) Failure {
	mode := runrec.ModeCrash
	if timedOut {
		mode = runrec.ModeTimeout
	}
	n := s.Failures + 1
	return Failure{Mode: mode, Count: n, Escalate: n >= 2}
}

// MaxRepairs bounds the extra turns spent getting a valid result.
const MaxRepairs = 3

var ErrNoResult = errors.New("the run ended without returning a result")

// A Repair either resumes with Prompt or needs the original brief in a
// fresh session. The zero value ends the run.
type Repair struct {
	Prompt string
	Fresh  bool
}

func NextRepair(session string, used int, reason error) Repair {
	switch {
	case reason == nil, used >= MaxRepairs:
		return Repair{}
	case session == "", errors.Is(reason, agentrun.ErrSessionNotFound):
		return Repair{Fresh: true}
	case errors.Is(reason, ErrNoResult):
		return Repair{Prompt: "You ended without returning a result. Return the complete result matching the supplied schema."}
	default:
		return Repair{Prompt: "Your result was rejected. Fix every error below and return the complete result matching the supplied schema. " +
			"Change only what the errors need.\n\n" + reason.Error()}
	}
}

// ErrNetwork marks a launch error from a fetch or another network call: the
// run never started, and a later tick may start it.
var ErrNetwork = errors.New("network call failed")

// ErrHeadNotFetched marks a PR head the local clone does not have: it was
// pushed after this tick's fetch, and a later fetch brings it.
var ErrHeadNotFetched = errors.New("PR head is not fetched yet")

// ErrInfra marks an error of the container runtime (InfraFailure): docker is
// down, or a network, image or volume it needs is missing.
var ErrInfra = errors.New("container runtime failed")

// LaunchFailure is the outcome kind of a run whose launch failed with err:
// Interrupted when a network call or the container runtime failed or the
// dispatcher is stopping, which is not the run's fault and counts no
// failure; else Failed.
func LaunchFailure(err error) string {
	if errors.Is(err, ErrNetwork) || errors.Is(err, ErrInfra) || errors.Is(err, context.Canceled) {
		return Interrupted
	}
	return Failed
}

// Classify decides whether the run still owns the bead and can deliver a
// result. Only a lost session inherited from an earlier run gets a free
// restart. Repeating that fallback on a fresh start would bypass the cap.
func Classify(run string, after *beadtype.Bead, e Exit) string {
	if after.Status != beadtype.StatusInProgress || after.Assignee != run {
		return ClaimLost
	}
	_, limited := errors.AsType[*agentrun.LimitError](e.Result.Err)
	switch {
	case limited, e.Lost, e.Infra, errors.Is(e.Result.Err, agentrun.ErrLogRead):
		return Interrupted
	case e.TimedOut:
		return Failed
	case errors.Is(e.Result.Err, agentrun.ErrSessionNotFound):
		if e.Resumed {
			return ResumeFailed
		}
		return Failed
	case e.HasJob:
		return CheckResult
	default:
		return Failed
	}
}
