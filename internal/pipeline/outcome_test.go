package pipeline

import (
	"context"
	"errors"
	"fmt"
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
	held := &beadtype.Bead{ID: "b", Status: "in_progress", Assignee: "run-2"}
	crashOnce := hist(rec(t0, "run: run-1", "skill: dispatcher", "mode: crash"))
	if o := Classify("run-2", held, st(), Exit{}); o.Kind != Failed || o.Escalate {
		t.Errorf("first crash: %+v", o)
	}
	if o := Classify("run-2", held, fold(crashOnce...), Exit{TimedOut: true}); o.Kind != Failed || o.Mode != runrec.ModeTimeout || !o.Escalate {
		t.Errorf("second failure: %+v", o)
	}
	if o := Classify("run-2", held, fold(crashOnce...), Exit{Result: agentrun.Result{Err: &agentrun.LimitError{}}}); o.Kind != Interrupted {
		t.Errorf("limit: %+v", o)
	}
	if o := Classify("run-2", held, fold(crashOnce...), Exit{Infra: true}); o.Kind != Interrupted {
		t.Errorf("docker failed to run the agent: %+v", o)
	}
	limitBetween := hist(rec(t0, "run: run-1", "skill: dispatcher", "mode: crash"), rec(t0, "run: run-x", "skill: dispatcher", "mode: interrupted"))
	if o := Classify("run-2", held, fold(limitBetween...), Exit{}); !o.Escalate {
		t.Errorf("an interruption does not reset the failure count: %+v", o)
	}
	answered := hist(crashOnce[0], answer("Try again, the flaky test is fixed."))
	if o := Classify("run-2", held, fold(answered...), Exit{}); o.Escalate {
		t.Errorf("the lead's answer starts a fresh count: %+v", o)
	}
	if o := Classify("run-2", held, st(), Exit{Result: agentrun.Result{Err: agentrun.ErrSessionNotFound}}); o.Kind != ResumeFailed {
		t.Errorf("resume: %+v", o)
	}
	blocked := &beadtype.Bead{ID: "b", Status: "blocked", Labels: []string{beadtype.NeedsHuman, beadtype.StageImplement}}
	if o := Classify("run-2", blocked, st(), Exit{}); o.Kind != Escalated {
		t.Errorf("escalated: %+v", o)
	}
	moved := &beadtype.Bead{ID: "b", Status: "open", Labels: []string{beadtype.StageCI}}
	if o := Classify("run-2", moved, st(), Exit{}); o.Kind != Advanced {
		t.Errorf("advanced: %+v", o)
	}
}
