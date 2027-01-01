package pipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestRecoveryExit(t *testing.T) {
	partial := agentrun.Result{SessionID: "s"}
	complete := agentrun.Result{SessionID: "s", Structured: []byte("{}")}
	killedPartial, killedComplete := partial, complete
	killedPartial.Killed, killedComplete.Killed = true, true

	for _, tc := range []struct {
		name     string
		result   agentrun.Result
		stopped  bool
		wantLost bool
	}{
		{"unavailable", agentrun.Result{}, false, true},
		{"partial", partial, false, true},
		{"complete", complete, false, false},
		{"killed partial", killedPartial, false, true},
		{"killed complete", killedComplete, false, true},
		{"stopped partial", partial, true, true},
		{"stopped complete", complete, true, true},
		{"stopped and killed partial", killedPartial, true, true},
		{"stopped and killed complete", killedComplete, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := Exit{Result: tc.result, Lost: tc.wantLost}
			if got := RecoveryExit(tc.result, tc.stopped); !reflect.DeepEqual(got, want) {
				t.Errorf("RecoveryExit = %+v, want %+v", got, want)
			}
		})
	}
}

func TestShutdownExit(t *testing.T) {
	finished := agentrun.Result{SessionID: "s", Structured: []byte("{}")}
	killed := agentrun.Result{SessionID: "s", Killed: true}
	for _, tc := range []struct {
		name     string
		result   agentrun.Result
		timedOut bool
		want     Exit
	}{
		{"finished", finished, false, Exit{Result: finished}},
		{"finished despite timeout", finished, true, Exit{Result: finished}},
		{"killed at shutdown", killed, false, Exit{Result: killed, Lost: true}},
		{"killed at timeout", killed, true, Exit{Result: killed, TimedOut: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShutdownExit(tc.result, tc.timedOut); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ShutdownExit = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLaunchFailure(t *testing.T) {
	t.Parallel()

	const model = "claude:attempted"
	stopped := &Stopped{Model: "other:stopped", Session: "s-1"}
	infra := fmt.Errorf("clone step: %w: %w", ErrInfra, errors.New("exit status 125"))
	network := fmt.Errorf("git fetch: %w: %w", ErrNetwork, errors.New("exit status 128"))
	cleanup := fmt.Errorf("start: %w", agentrun.ErrCleanup)

	keepClaim := LaunchOutcome{Action: LaunchKeepClaim}
	failed := LaunchOutcome{Action: LaunchFailed}
	release := LaunchOutcome{Action: LaunchRelease}
	interrupt := LaunchOutcome{Action: LaunchInterrupt, Model: model}
	resumable := LaunchOutcome{Action: LaunchInterrupt, Model: "other:stopped", Session: "s-1"}

	for _, c := range []struct {
		name    string
		err     error
		stopped *Stopped
		want    LaunchOutcome
	}{
		{"cleanup failed", cleanup, nil, keepClaim},
		{"cleanup precedes docker down", errors.Join(infra, cleanup), stopped, keepClaim},
		{"cleanup precedes a network error", errors.Join(network, cleanup), nil, keepClaim},
		{"cleanup precedes a cancellation", errors.Join(context.Canceled, cleanup), nil, keepClaim},
		{"docker down", infra, nil, interrupt},
		{"docker down keeps the stopped run", infra, stopped, resumable},
		{"docker down keeps a stopped run with no session", infra, &Stopped{Model: "other:stopped"}, LaunchOutcome{Action: LaunchInterrupt, Model: "other:stopped"}},
		{"docker down precedes a network error", errors.Join(network, infra), stopped, resumable},
		{"docker down precedes a cancellation", errors.Join(context.Canceled, infra), nil, interrupt},
		{"fetch failed", network, stopped, release},
		{"network, wrapped twice", fmt.Errorf("prepare: %w", fmt.Errorf("find PR: %w", ErrNetwork)), nil, release},
		{"dispatcher stopping", fmt.Errorf("git fetch: %w", context.Canceled), stopped, release},
		{"setup failed", errors.New(`setup "make" failed: exit status 2`), stopped, failed},
		{"unknown provider", errors.New(`unknown provider "missing"`), nil, failed},
		{"deadline is no network mark", context.DeadlineExceeded, nil, failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := LaunchFailure(c.err, model, c.stopped); got != c.want {
				t.Errorf("LaunchFailure(%v, %q, %+v) = %+v, want %+v", c.err, model, c.stopped, got, c.want)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	held := &beadtype.Bead{ID: "b", Status: beadtype.StatusInProgress, Assignee: "run-2"}
	blocked := &beadtype.Bead{ID: "b", Status: beadtype.StatusBlocked, Labels: []string{beadtype.NeedsHuman, beadtype.StageImplement}}
	moved := &beadtype.Bead{ID: "b", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageCI}}
	missing := agentrun.Result{Err: agentrun.ErrSessionNotFound}
	limited := agentrun.Result{Err: errors.Join(agentrun.ErrSessionNotFound, &agentrun.LimitError{})}
	for _, tc := range []struct {
		name  string
		after *beadtype.Bead
		exit  Exit
		want  string
	}{
		{"crash", held, Exit{}, Failed},
		{"validate even on nonzero exit", held, Exit{HasJob: true, Result: agentrun.Result{ExitCode: 1}}, CheckResult},
		{"missing author session", held, Exit{HasJob: true, Resumed: true, Result: missing}, ResumeFailed},
		{"missing session on a fresh start", held, Exit{HasJob: true, Result: missing}, Failed},
		{"quota wins over missing session", held, Exit{HasJob: true, Resumed: true, Result: limited}, Interrupted},
		{"interrupted resume", held, Exit{Resumed: true, Lost: true, Result: missing}, Interrupted},
		{"timed out resume", held, Exit{Resumed: true, TimedOut: true, Result: missing}, Failed},
		{"unreadable log", held, Exit{HasJob: true, Result: agentrun.Result{Err: agentrun.ErrLogRead}}, Interrupted},
		{"docker failed to run the agent", held, Exit{HasJob: true, Infra: true}, Interrupted},
		{"already escalated", blocked, Exit{HasJob: true}, ClaimLost},
		{"already moved", moved, Exit{HasJob: true, Resumed: true, Result: missing}, ClaimLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify("run-2", tc.after, tc.exit); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNextRepair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		used          int
		reason        error
		fresh         bool
		prompt        string
	}{
		{"missing output", "s", 0, ErrNoResult, false, "without returning a result"},
		{"last repair", "s", MaxRepairs - 1, errors.New("wrong head"), false, "wrong head"},
		{"no skill session", "", 0, ErrNoResult, true, ""},
		{"lost session", "s", 1, fmt.Errorf("resume: %w", agentrun.ErrSessionNotFound), true, ""},
		{"exhausted", "s", MaxRepairs, ErrNoResult, false, ""},
		{"lost at cap", "", MaxRepairs, agentrun.ErrSessionNotFound, false, ""},
		{"accepted", "s", 0, nil, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NextRepair(tc.session, tc.used, tc.reason)
			if got.Fresh != tc.fresh || (got.Prompt == "") != (tc.prompt == "") || !strings.Contains(got.Prompt, tc.prompt) {
				t.Errorf("NextRepair = %+v, want fresh=%v and prompt containing %q", got, tc.fresh, tc.prompt)
			}
		})
	}
}

func TestNextFailure(t *testing.T) {
	crash := rec(t0, "run: run-1", "skill: dispatcher", "mode: crash")
	interruption := rec(t0, "run: run-x", "skill: dispatcher", "mode: interrupted")
	for _, tc := range []struct {
		name    string
		state   State
		timeout bool
		want    Failure
	}{
		{"first crash", State{}, false, Failure{Mode: runrec.ModeCrash, Count: 1}},
		{"second failure", fold(crash), true, Failure{Mode: runrec.ModeTimeout, Count: 2, Escalate: true}},
		{"interrupted in between", fold(crash, interruption), false, Failure{Mode: runrec.ModeCrash, Count: 2, Escalate: true}},
		{"lead answered", fold(crash, answer("Try again.")), false, Failure{Mode: runrec.ModeCrash, Count: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NextFailure(tc.state, tc.timeout); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestFailedRunRecord(t *testing.T) {
	t.Parallel()
	question := func(proposal, ask string) *contract.Question {
		return &contract.Question{
			Proposal: proposal,
			Ask:      ask,
			Options: []contract.Option{
				{Choice: "Try again in a fresh run", Consequence: "the bead goes back to work as it is."},
				{Choice: "Read the run log, then reply with what to change", Consequence: "the next run follows your words.", Lead: contract.LeadActs},
			},
			Pick: "A", Why: "the cause is not known without the log, and a fresh run costs only time.",
		}
	}
	said := func(text string) agentrun.Result { return agentrun.Result{Text: text} }
	once := State{Failures: 1}
	long := strings.Repeat("é", 301)
	for _, tc := range []struct {
		name          string
		state         State
		exit          Exit
		why           string
		want          runrec.Write
		event, detail string
	}{
		{
			name:  "first crash",
			want:  runrec.Write{Mode: runrec.ModeCrash, Handoff: "the run ended without the outcome contract Retrying once in a fresh run."},
			event: events.RunRetried, detail: "crash, failure 1 → retry",
		},
		{
			name: "first crash with a last message", exit: Exit{Result: said("  I am\n\tstuck ")},
			want:  runrec.Write{Mode: runrec.ModeCrash, Handoff: "the run ended without the outcome contract. Its last message: I am stuck Retrying once in a fresh run."},
			event: events.RunRetried, detail: "crash, failure 1 → retry",
		},
		{
			name: "first timeout", exit: Exit{TimedOut: true},
			want:  runrec.Write{Mode: runrec.ModeTimeout, Handoff: "the run was stopped at the 45m0s timeout; its branch is kept Retrying once in a fresh run."},
			event: events.RunRetried, detail: "timeout, failure 1 → retry",
		},
		{
			name: "an explicit reason is kept as given, without the last message", exit: Exit{Result: said("oops")}, why: "push refused:\n  behind",
			want:  runrec.Write{Mode: runrec.ModeCrash, Handoff: "push refused:\n  behind Retrying once in a fresh run."},
			event: events.RunRetried, detail: "crash, failure 1 → retry",
		},
		{
			name: "second crash", state: once,
			want: runrec.Write{Mode: runrec.ModeCrash, Handoff: "the run ended without the outcome contract", Question: question(
				"It stopped twice before finishing; last time it stopped without reporting a result. I'll try again in a fresh run.",
				"implement-bead failed twice in a row at stage:implement: the run ended without the outcome contract. The run log is /runs/r.log.")},
			event: events.RunCrashed, detail: "crash, failure 2 → needs-human",
		},
		{
			name: "second timeout keeps the last message out of the proposal", state: once, exit: Exit{TimedOut: true, Result: said("still\ntesting")},
			want: runrec.Write{Mode: runrec.ModeTimeout, Handoff: "the run was stopped at the 45m0s timeout; its branch is kept. Its last message: still testing", Question: question(
				"It stopped twice before finishing; last time it ran past the 45m0s time limit. I'll try again in a fresh run.",
				"implement-bead failed twice in a row at stage:implement: the run was stopped at the 45m0s timeout; its branch is kept. Its last message: still testing. The run log is /runs/r.log.")},
			event: events.RunCrashed, detail: "timeout, failure 2 → needs-human",
		},
		{
			name: "third failure, explicit reason on one line for the lead", state: State{Failures: 2}, why: "push refused:\n  behind",
			want: runrec.Write{Mode: runrec.ModeCrash, Handoff: "push refused:\n  behind", Question: question(
				"It stopped twice before finishing; last time push refused: behind. I'll try again in a fresh run.",
				"implement-bead failed twice in a row at stage:implement: push refused: behind. The run log is /runs/r.log.")},
			event: events.RunCrashed, detail: "crash, failure 3 → needs-human",
		},
		{
			name: "long last message cut by runes", exit: Exit{Result: said(long)},
			want: runrec.Write{Mode: runrec.ModeCrash, Handoff: "the run ended without the outcome contract. Its last message: " +
				strings.Repeat("é", 300) + "… Retrying once in a fresh run."},
			event: events.RunRetried, detail: "crash, failure 1 → retry",
		},
		{
			name: "long explicit reason cut by runes in the question only", state: once, why: long,
			want: runrec.Write{Mode: runrec.ModeCrash, Handoff: long, Question: question(
				"It stopped twice before finishing; last time "+strings.Repeat("é", 120)+"…. I'll try again in a fresh run.",
				"implement-bead failed twice in a row at stage:implement: "+strings.Repeat("é", 300)+"…. The run log is /runs/r.log.")},
			event: events.RunCrashed, detail: "crash, failure 2 → needs-human",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, event, detail := FailedRun{
				State: tc.state, Exit: tc.exit, Why: tc.why, Timeout: 45 * time.Minute,
				Skill: runrec.SkillImplement, Stage: beadtype.StageImplement, Log: "/runs/r.log",
			}.Record()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("record = %+v\nwant %+v\nquestion = %+v\nwant %+v", got, tc.want, got.Question, tc.want.Question)
			}
			if event != tc.event || detail != tc.detail {
				t.Errorf("event = %s %q, want %s %q", event, detail, tc.event, tc.detail)
			}
		})
	}
}

func TestInterruptedRunRecord(t *testing.T) {
	t.Parallel()
	infraQuestion := func(n int, why string) *contract.Question {
		return &contract.Question{
			Proposal: "Docker could not run this bead's runs. Once `factory doctor` passes, I'll try again.",
			Ask:      fmt.Sprintf("The container runtime failed this bead's last %d runs, the latest with: %s", n, why),
			Options: []contract.Option{
				{Choice: "Try again", Consequence: "the next run starts; run `factory doctor` first to see that docker works."},
				{Choice: "Fix docker, then answer", Consequence: "the bead waits until you answer.", Lead: contract.LeadActs},
			},
			Pick: "B", Why: "the runs fail before the agent starts, so a retry fails the same way until docker is fixed.",
		}
	}
	const logFile = "/runs/r.log"
	const exit125Why = "docker could not run the agent (exit 125); see " + logFile
	setupErr := fmt.Errorf("clone step: %w: exit status 125", ErrInfra)
	setupWhy := "docker could not ready the run: clone step: container runtime failed: exit status 125"
	longTail := strings.Repeat("é", 301)
	logPrefix := "agent log could not be read: "
	longLogErr := fmt.Errorf("%w: %s", agentrun.ErrLogRead, longTail)
	longLogWhy := logPrefix + strings.Repeat("é", 300-len(logPrefix)) + "…"
	setupPrefix := "clone step: container runtime failed: "
	longSetupErr := fmt.Errorf("clone step: %w: %s", ErrInfra, longTail)
	longSetupWhy := "docker could not ready the run: " + setupPrefix + strings.Repeat("é", 300-len(setupPrefix)) + "…"

	for _, tc := range []struct {
		name          string
		state         State
		err           error
		infra         bool
		want          runrec.Write
		event, detail string
	}{
		{
			name:  "dispatcher stop",
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (the dispatcher stopped while it ran); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: the dispatcher stopped while it ran",
		},
		{
			name:  "dispatcher stop ignores unrelated error",
			err:   errors.New("signal: terminated"),
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (the dispatcher stopped while it ran); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: the dispatcher stopped while it ran",
		},
		{
			name:  "usage limit",
			err:   &agentrun.LimitError{Line: "Claude usage limit reached"},
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (usage limit: Claude usage limit reached); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: usage limit: Claude usage limit reached",
		},
		{
			name:  "usage limit takes precedence over infra flag and threshold",
			state: State{Infra: MaxInfra - 1},
			err:   fmt.Errorf("run: %w", &agentrun.LimitError{Line: "quota exhausted"}),
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (usage limit: quota exhausted); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: usage limit: quota exhausted",
		},
		{
			name:  "usage limit takes precedence over ErrInfra",
			state: State{Infra: MaxInfra - 1},
			err:   errors.Join(setupErr, &agentrun.LimitError{Line: "quota exhausted"}),
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (usage limit: quota exhausted); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: usage limit: quota exhausted",
		},
		{
			name:  "unreadable log",
			err:   fmt.Errorf("%w:\n  unexpected\tEOF", agentrun.ErrLogRead),
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (agent log could not be read: unexpected EOF); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: agent log could not be read: unexpected EOF",
		},
		{
			name:  "long unreadable log cut by runes",
			err:   longLogErr,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (" + longLogWhy + "); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: " + longLogWhy,
		},
		{
			name:  "cleanup failure",
			err:   fmt.Errorf("%w:\n  container still running", agentrun.ErrCleanup),
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Handoff: "interrupted (agent teardown could not be confirmed: container still running); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: agent teardown could not be confirmed: container still running",
		},
		{
			name:  "docker exit 125 first failure",
			err:   errors.New("docker: Error response from daemon"),
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: "interrupted (" + exit125Why + "); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: " + exit125Why + "; not counted as a failure",
		},
		{
			name:  "docker exit 125 one before MaxInfra",
			state: State{Infra: MaxInfra - 2},
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: "interrupted (" + exit125Why + "); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: " + exit125Why + "; not counted as a failure",
		},
		{
			name:  "docker exit 125 at MaxInfra asks the lead",
			state: State{Infra: MaxInfra - 1},
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: exit125Why, Question: infraQuestion(MaxInfra, exit125Why)},
			event: events.RunEnded, detail: fmt.Sprintf("interrupted: %s; %d in a row → needs-human", exit125Why, MaxInfra),
		},
		{
			name:  "docker exit 125 past MaxInfra asks the lead",
			state: State{Infra: MaxInfra},
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: exit125Why, Question: infraQuestion(MaxInfra+1, exit125Why)},
			event: events.RunEnded, detail: fmt.Sprintf("interrupted: %s; %d in a row → needs-human", exit125Why, MaxInfra+1),
		},
		{
			name:  "docker setup failure first failure",
			err:   fmt.Errorf("clone step: %w:\n  exit status 125", ErrInfra),
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: "interrupted (" + setupWhy + "); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: " + setupWhy + "; not counted as a failure",
		},
		{
			name:  "docker setup failure without infra flag",
			err:   setupErr,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: "interrupted (" + setupWhy + "); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: " + setupWhy + "; not counted as a failure",
		},
		{
			name:  "long docker setup failure cut by runes",
			err:   longSetupErr,
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: "interrupted (" + longSetupWhy + "); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: " + longSetupWhy + "; not counted as a failure",
		},
		{
			name:  "docker setup failure one before MaxInfra",
			state: State{Infra: MaxInfra - 2},
			err:   setupErr,
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: "interrupted (" + setupWhy + "); not counted as a failure"},
			event: events.RunEnded, detail: "interrupted: " + setupWhy + "; not counted as a failure",
		},
		{
			name:  "docker setup failure at MaxInfra asks the lead",
			state: State{Infra: MaxInfra - 1},
			err:   setupErr,
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: setupWhy, Question: infraQuestion(MaxInfra, setupWhy)},
			event: events.RunEnded, detail: fmt.Sprintf("interrupted: %s; %d in a row → needs-human", setupWhy, MaxInfra),
		},
		{
			name:  "docker setup failure past MaxInfra asks the lead",
			state: State{Infra: MaxInfra},
			err:   setupErr,
			infra: true,
			want:  runrec.Write{Mode: runrec.ModeInterrupted, Infra: true, Handoff: setupWhy, Question: infraQuestion(MaxInfra+1, setupWhy)},
			event: events.RunEnded, detail: fmt.Sprintf("interrupted: %s; %d in a row → needs-human", setupWhy, MaxInfra+1),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, event, detail := InterruptedRun{
				State: tc.state, Err: tc.err, Infra: tc.infra, Log: logFile,
			}.Record()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("record = %+v\nwant %+v\nquestion = %+v\nwant %+v", got, tc.want, got.Question, tc.want.Question)
			}
			if event != tc.event || detail != tc.detail {
				t.Errorf("event = %s %q, want %s %q", event, detail, tc.event, tc.detail)
			}
		})
	}
}
