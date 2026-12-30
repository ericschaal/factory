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

func TestLaunchFailure(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"fetch failed", fmt.Errorf("git fetch: %w: %w", ErrNetwork, errors.New("exit status 128")), Interrupted},
		{"network, wrapped twice", fmt.Errorf("prepare: %w", fmt.Errorf("find PR: %w", ErrNetwork)), Interrupted},
		{"dispatcher stopping", fmt.Errorf("git fetch: %w", context.Canceled), Interrupted},
		{"docker down", fmt.Errorf("clone step: %w: %w", ErrInfra, errors.New("exit status 125")), Interrupted},
		{"setup failed", errors.New(`setup "make" failed: exit status 2`), Failed},
		{"unknown provider", errors.New(`unknown provider "missing"`), Failed},
		{"deadline is no network mark", context.DeadlineExceeded, Failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := LaunchFailure(c.err); got != c.want {
				t.Errorf("LaunchFailure(%v) = %s, want %s", c.err, got, c.want)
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
