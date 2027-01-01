package dispatch

import (
	"context"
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

type heartbeatStore struct {
	beadStore
	heartbeat func(context.Context, string, string) error
}

func (s heartbeatStore) Heartbeat(ctx context.Context, id, actor string) error {
	return s.heartbeat(ctx, id, actor)
}

func TestHeartbeatFailures(t *testing.T) {
	var out strings.Builder
	r := &Repo{Name: "demo"}
	run := &fakeRun{done: make(chan struct{}), killed: make(chan struct{})}
	close(run.done)
	first := &liveRun{id: "run-a", repo: r, bead: &beads.Bead{ID: "t-1"}, run: run}
	second := &liveRun{id: "run-b", repo: r, bead: &beads.Bead{ID: "t-2"}}
	d := &Dispatcher{Out: &out, runs: map[string]*liveRun{first.id: first, second.id: second}}

	for i, tick := range []struct {
		err  error
		want string
	}{
		{errors.New("store\noffline"), "store offline"},
		{errors.New("store\noffline"), ""},
		{errors.New("claim lost"), "claim lost"},
		{nil, ""},
		{errors.New("claim lost"), "claim lost"},
	} {
		out.Reset()
		var a, b int
		r.BD = heartbeatStore{heartbeat: func(_ context.Context, id, actor string) error {
			switch {
			case id == first.bead.ID && actor == first.id:
				a++
				return tick.err
			case id == second.bead.ID && actor == second.id:
				b++
				return nil
			default:
				t.Fatalf("unexpected heartbeat for %s by %s", id, actor)
				return nil
			}
		}}
		d.heartbeat(t.Context(), r)
		if a != 1 || b != 1 {
			t.Errorf("tick %d: heartbeat counts = %d, %d, want one each", i, a, b)
		}
		if d.runs[first.id] != first || run.kills.Load() != 0 {
			t.Fatalf("tick %d: failed renewal removed or stopped the run", i)
		}
		got := out.String()
		if tick.want == "" {
			if got != "" {
				t.Errorf("tick %d: unexpected log %q", i, got)
			}
			continue
		}
		if strings.Count(got, "\n") != 1 || !strings.Contains(got, "demo t-1: heartbeat failed for run run-a: "+tick.want) {
			t.Errorf("tick %d: log = %q, want one line identifying the run and %q", i, got, tick.want)
		}
	}
}

func TestHeartbeatCanceledDuringRenewal(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out strings.Builder
	r := &Repo{BD: heartbeatStore{heartbeat: func(ctx context.Context, _, _ string) error {
		cancel()
		return ctx.Err()
	}}}
	lr := &liveRun{id: "run-a", repo: r, bead: &beads.Bead{ID: "t-1"}}
	d := &Dispatcher{Out: &out, runs: map[string]*liveRun{lr.id: lr}}
	d.heartbeat(ctx, r)
	if ctx.Err() == nil || out.Len() != 0 {
		t.Errorf("expected silent cancellation, got err %v and log %q", ctx.Err(), out.String())
	}
}
