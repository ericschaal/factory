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
	TimedOut bool // killed at the run timeout
	Lost     bool // the dispatcher restarted or stopped while it ran
	// Infra: the container runtime failed to run the agent (InfraExit), the
	// factory's fault, not the run's.
	Infra bool
}

// Outcome kinds.
const (
	Advanced     = "advanced"      // the run met the contract and moved the bead on
	Escalated    = "escalated"     // the run met the contract and asked the lead
	Failed       = "failed"        // no outcome: crash or timeout
	Interrupted  = "interrupted"   // no outcome, not the run's fault: limit or restart
	ResumeFailed = "resume-failed" // the author's session was gone; start fresh
)

// Outcome is what a finished run means for its bead.
type Outcome struct {
	Kind string
	Mode string // dispatcher record mode for Failed and Interrupted
	// Failures counts this failure and the ones just before it at this stage.
	Failures int
	// Escalate: the second failure in a row; the bead goes to the lead.
	Escalate bool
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

// Classify judges a finished run from the bead's state after it, never from
// the exit code: the outcome contract is a bd write, so bd is the truth.
func Classify(run string, after *beadtype.Bead, s State, e Exit) Outcome {
	if after.Status == beadtype.StatusInProgress && after.Assignee == run {
		var limit *agentrun.LimitError
		switch {
		case errors.Is(e.Result.Err, agentrun.ErrSessionNotFound):
			return Outcome{Kind: ResumeFailed}
		case errors.As(e.Result.Err, &limit) || e.Lost || e.Infra:
			return Outcome{Kind: Interrupted, Mode: runrec.ModeInterrupted}
		}
		mode := runrec.ModeCrash
		if e.TimedOut {
			mode = runrec.ModeTimeout
		}
		n := s.Failures + 1
		return Outcome{Kind: Failed, Mode: mode, Failures: n, Escalate: n >= 2}
	}
	if after.Has(beadtype.NeedsHuman) && after.Status == beadtype.StatusBlocked {
		return Outcome{Kind: Escalated}
	}
	return Outcome{Kind: Advanced}
}
