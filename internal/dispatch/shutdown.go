package dispatch

import (
	"context"
	"maps"
	"time"

	"github.com/ericschaal/factory/internal/pipeline"
)

// Key by completion channel because a digest retry can overlap an earlier
// batch for the same repositories.
type helperRuns map[<-chan struct{}]context.CancelFunc

func (d *Dispatcher) startHelper(ctx context.Context, fn func(context.Context)) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	d.mu.Lock()
	d.helpers[done] = cancel
	d.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			d.mu.Lock()
			delete(d.helpers, done)
			close(done)
			d.mu.Unlock()
		}()
		fn(ctx)
	}()
}

func (d *Dispatcher) helperRuns() helperRuns {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.helpers)
}

func (runs helperRuns) cancel() {
	for _, cancel := range runs {
		cancel()
	}
}

func (runs helperRuns) wait(ctx context.Context) error {
	for done := range runs {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Shutdown applies the results of runs that already ended, then stops every
// live run and puts its bead back. Interrupted runs are not failures.
// Digest batches and the retro share the shutdown deadline for cleanup.
func (d *Dispatcher) Shutdown() {
	d.stopping = true
	if d.Tart != nil {
		defer d.Tart.stopAll(d.logf)
	}
	defer func() { d.stopping = false }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	helpers := d.helperRuns()
	helpers.cancel()
	d.reapRuns(ctx)
	for _, lr := range d.liveRuns() {
		if lr.pending != nil {
			// Apply failed. Keep the claim so recovery can retry after restart.
			d.mu.Lock()
			delete(d.runs, lr.id)
			d.mu.Unlock()
			continue
		}
		lr.run.Kill()
		res := lr.run.Wait()
		d.endRun(ctx, lr, pipeline.ShutdownExit(res, lr.timedOut))
	}
	if err := d.stopPlanning(ctx); err != nil {
		d.logf("waiting for planning rounds to stop: %v", err)
	}
	d.stopProbes()
	if err := helpers.wait(ctx); err != nil {
		d.logf("waiting for digest and retro to stop: %v", err)
	}
}
