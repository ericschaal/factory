package dispatch

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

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
