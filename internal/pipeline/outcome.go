package pipeline

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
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

// RecoveryExit accepts a zero result when the saved run could not be read.
func RecoveryExit(res agentrun.Result, stopped bool) Exit {
	return Exit{Result: res, Lost: stopped || res.Killed || res.Structured == nil}
}

// ShutdownExit accounts for a run that may have finished before Kill took effect.
func ShutdownExit(res agentrun.Result, timedOut bool) Exit {
	return Exit{
		Result:   res,
		TimedOut: timedOut && res.Killed,
		Lost:     res.Killed && !timedOut,
	}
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

// FailedRun is what the dispatcher saw of a run that failed.
type FailedRun struct {
	State   State // the bead's state while the run held it
	Exit    Exit
	Why     string // why the run failed; "" when all there is to go by is Exit
	Timeout time.Duration
	Skill   string
	Stage   string
	Log     string // path of the run's log
}

// Record is what the failure leaves on the bead, and the event that announces
// it. The record asks the lead a question when NextFailure escalates.
func (f FailedRun) Record() (w runrec.Write, event, detail string) {
	next := NextFailure(f.State, f.Exit.TimedOut)
	why, cause := f.Why, f.Why // cause is for the lead, without the run's last message
	if why == "" {
		why, cause = "the run ended without the outcome contract", "it stopped without reporting a result"
		if f.Exit.TimedOut {
			why = fmt.Sprintf("the run was stopped at the %s timeout; its branch is kept", f.Timeout)
			cause = fmt.Sprintf("it ran past the %s time limit", f.Timeout)
		}
		if f.Exit.Result.Text != "" {
			why += ". Its last message: " + OneLine(f.Exit.Result.Text, 300)
		}
	}
	w = runrec.Write{Mode: next.Mode, Handoff: why}
	if !next.Escalate {
		w.Handoff += " Retrying once in a fresh run."
		return w, events.RunRetried, fmt.Sprintf("%s, failure %d → retry", next.Mode, next.Count)
	}
	w.Question = &contract.Question{
		Proposal: "It stopped twice before finishing; last time " + OneLine(cause, 120) + ". I'll try again in a fresh run.",
		Ask:      fmt.Sprintf("%s failed twice in a row at %s: %s. The run log is %s.", f.Skill, f.Stage, OneLine(why, 300), f.Log),
		Options: []contract.Option{
			{Choice: "Try again in a fresh run", Consequence: "the bead goes back to work as it is."},
			{Choice: "Read the run log, then reply with what to change", Consequence: "the next run follows your words.", Lead: contract.LeadActs},
		},
		Pick: "A", Why: "the cause is not known without the log, and a fresh run costs only time.",
	}
	return w, events.RunCrashed, fmt.Sprintf("%s, failure %d → needs-human", next.Mode, next.Count)
}

// InterruptedRun is what the dispatcher saw of an interrupted run.
type InterruptedRun struct {
	State State  // the bead's state while the run held it
	Err   error  // error from the run or its container setup, if any
	Infra bool   // the container runtime failed to run the agent (InfraExit)
	Log   string // path of the run's log
}

// Record is what the interruption leaves on the bead, and the event that
// announces it. Container runtime failures ask the lead a question once
// MaxInfra happen in a row.
func (r InterruptedRun) Record() (w runrec.Write, event, detail string) {
	if limit, ok := errors.AsType[*agentrun.LimitError](r.Err); ok {
		why := "usage limit: " + limit.Line
		return runrec.Write{
			Mode:    runrec.ModeInterrupted,
			Handoff: "interrupted (" + why + "); not counted as a failure",
		}, events.RunEnded, "interrupted: " + why
	}
	if errors.Is(r.Err, ErrInfra) || r.Infra {
		why := "docker could not run the agent (exit 125); see " + r.Log
		if errors.Is(r.Err, ErrInfra) {
			why = "docker could not ready the run: " + OneLine(r.Err.Error(), 300)
		}
		n := r.State.Infra + 1
		w = runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Question: InfraQuestion(n, why)}
		if w.Question != nil {
			w.Handoff = why
			return w, events.RunEnded, fmt.Sprintf("interrupted: %s; %d in a row → needs-human", why, n)
		}
		w.Handoff = "interrupted (" + why + "); not counted as a failure"
		return w, events.RunEnded, "interrupted: " + why + "; not counted as a failure"
	}
	why := "the dispatcher stopped while it ran"
	if errors.Is(r.Err, agentrun.ErrLogRead) || errors.Is(r.Err, agentrun.ErrCleanup) {
		why = OneLine(r.Err.Error(), 300)
	}
	return runrec.Write{
		Mode:    runrec.ModeInterrupted,
		Handoff: "interrupted (" + why + "); not counted as a failure",
	}, events.RunEnded, "interrupted: " + why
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

// LaunchAction is what to do with a run whose process never started.
type LaunchAction string

const (
	LaunchKeepClaim LaunchAction = "keep-claim" // a teardown is unconfirmed: leave the claim and workspace to recovery
	LaunchFailed    LaunchAction = "failed"     // record a failure of the run
	LaunchInterrupt LaunchAction = "interrupt"  // record an interruption, so consecutive runtime failures are counted
	LaunchRelease   LaunchAction = "release"    // free the claim with no record, so the bead's state stays as it was
)

// LaunchOutcome is LaunchFailure's decision. Model and Session are what an
// interruption's record carries; other actions leave them empty.
type LaunchOutcome struct {
	Action  LaunchAction
	Model   string
	Session string
}

// LaunchFailure decides what a launch of model that failed with err does to
// its bead. The latest record is what the next run resumes, so an
// interruption's record repeats the stopped run it would otherwise hide.
func LaunchFailure(err error, model string, stopped *Stopped) LaunchOutcome {
	switch {
	case errors.Is(err, agentrun.ErrCleanup):
		return LaunchOutcome{Action: LaunchKeepClaim}
	case errors.Is(err, ErrInfra):
		if stopped != nil {
			return LaunchOutcome{Action: LaunchInterrupt, Model: stopped.Model, Session: stopped.Session}
		}
		return LaunchOutcome{Action: LaunchInterrupt, Model: model}
	case errors.Is(err, ErrNetwork), errors.Is(err, context.Canceled):
		return LaunchOutcome{Action: LaunchRelease}
	default:
		return LaunchOutcome{Action: LaunchFailed}
	}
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
