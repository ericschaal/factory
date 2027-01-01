package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ericschaal/factory/internal/agent"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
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

func waitForHelpers(t *testing.T, d *Dispatcher) {
	t.Helper()
	if err := d.helperRuns().wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func helperRig(t *testing.T, be agent.Backend) (*Dispatcher, *fakeClock) {
	t.Helper()
	d, _, _, clock := retroRig(t, "")
	d.Global().DigestAt = "00:00"
	d.Backends["claude"] = be
	for _, r := range d.Repos {
		r.BD = emptyDigestStore{}
	}
	return d, clock
}

type heldAsk struct {
	canceled chan struct{}
	release  chan struct{}
}

func heldHelpers(t *testing.T) (*Dispatcher, *fakeClock, <-chan heldAsk) {
	t.Helper()
	started := make(chan heldAsk)
	d, clock := helperRig(t, &fakeBackend{ask: func(ctx context.Context, _ agent.Query) (string, error) {
		call := heldAsk{canceled: make(chan struct{}), release: make(chan struct{})}
		started <- call
		<-ctx.Done()
		close(call.canceled)
		<-call.release
		return "", ctx.Err()
	}})
	d.Repos = d.Repos[:1]
	return d, clock, started
}

func TestShutdownJoinsDigestAndRetro(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, _, started := heldHelpers(t)
		d.maybeDigest(t.Context())
		digest := <-started
		d.maybeRetro(t.Context())
		retro := <-started

		stopped := make(chan struct{})
		go func() {
			d.Shutdown()
			close(stopped)
		}()
		synctest.Wait()
		calls := []heldAsk{digest, retro}
		for _, call := range calls {
			select {
			case <-call.canceled:
			default:
				t.Error("shutdown waited before canceling both helpers")
			}
		}
		for _, call := range calls {
			synctest.Wait()
			select {
			case <-stopped:
				t.Error("shutdown returned with a helper still running")
			default:
			}
			close(call.release)
		}
		<-stopped
		if t.Context().Err() != nil || len(d.helperRuns()) != 0 || d.retro.busy {
			t.Fatal("shutdown did not finish both helpers under a live parent")
		}

		evs, err := d.Repos[0].Log.Read()
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]string{}
		for _, e := range evs {
			ids[e.Event] = e.Run
		}
		for start, end := range map[string]string{
			events.DigestStarted: events.DigestEnded,
			events.RetroStarted:  events.RetroEnded,
		} {
			if ids[start] == "" || ids[start] != ids[end] {
				t.Errorf("unmatched %s and %s in %v", start, end, ids)
			}
		}
	})
}

func TestHelperWaitDeadlineWithOverlappingDigests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, clock, started := heldHelpers(t)
		d.maybeDigest(t.Context())
		first := <-started
		clock.Add(pipeline.DigestRetry)
		d.maybeDigest(t.Context())
		second := <-started

		runs := d.helperRuns()
		runs.cancel()
		<-first.canceled
		<-second.canceled
		close(second.release)
		const timeout = 10 * time.Millisecond
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		if err := runs.wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("wait returned %v, want deadline exceeded", err)
		}
		if elapsed := time.Since(start); elapsed != timeout {
			t.Errorf("wait took %v, want %v", elapsed, timeout)
		}
		if got := len(d.helperRuns()); got != 1 {
			t.Errorf("%d active batches after timeout, want the first", got)
		}
		close(first.release)
		waitForHelpers(t, d)
		if len(d.helperRuns()) != 0 {
			t.Error("finished batch still tracked")
		}
	})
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
