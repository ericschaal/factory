package dispatch

import (
	"errors"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/sh"
)

func TestOneLineShowsShErrorStderr(t *testing.T) {
	cmd := "gh pr close 42 --comment " + strings.Repeat("x", 180)
	if len(cmd) <= 160 {
		t.Fatalf("cmd length %d must exceed 160", len(cmd))
	}
	err := &sh.Error{
		Cmd:    cmd,
		Code:   1,
		Stderr: "GraphQL: Pull request is already closed\n",
		Err:    errors.New("exit status 1"),
	}
	got := pipeline.OneLine(err.Error(), 160)
	if !strings.HasPrefix(got, "GraphQL: Pull request is already closed") {
		t.Errorf("OneLine(err.Error(), 160) = %q, want it to start with stderr", got)
	}
}

func TestLiveRunEvent(t *testing.T) {
	r := &Repo{Name: "demo", Path: t.TempDir()}
	tests := []struct {
		name      string
		usage     agentrun.Usage
		wantUsage bool
	}{
		{name: "without usage"},
		{name: "with usage", usage: agentrun.Usage{Input: 100, Output: 50, CostUSD: 0.12}, wantUsage: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lr := &liveRun{
				id:    "factory-run-1",
				repo:  r,
				bead:  &beads.Bead{ID: "t-1", Title: "Fix bug"},
				start: pipeline.Start{Model: "claude:sonnet"},
				usage: tc.usage,
			}
			ev := lr.event()
			if ev.Bead != "t-1" || ev.Title != "Fix bug" || ev.Run != "factory-run-1" || ev.Model != "claude:sonnet" {
				t.Errorf("event identity = %+v", ev)
			}
			if want := logPath(r, "factory-run-1"); ev.Link != want {
				t.Errorf("Link = %q, want %q", ev.Link, want)
			}
			if tc.wantUsage {
				if ev.Usage == nil || *ev.Usage != tc.usage {
					t.Errorf("Usage = %+v, want %+v", ev.Usage, tc.usage)
				}
			} else if ev.Usage != nil {
				t.Errorf("Usage = %+v, want nil", ev.Usage)
			}
		})
	}
}
