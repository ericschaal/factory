package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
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
