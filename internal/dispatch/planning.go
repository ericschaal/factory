package dispatch

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/pipeline"
)

type planningRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// planningCount counts the planning rounds going, in all repos when r is nil
// or in r.
func (d *Dispatcher) planningCount(r *Repo) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r != nil {
		if _, ok := d.planning[r.Name]; ok {
			return 1
		}
		return 0
	}
	return len(d.planning)
}

func (d *Dispatcher) startPlanning(ctx context.Context, r *Repo, fn func(context.Context)) {
	ctx, cancel := context.WithCancel(ctx)
	pr := &planningRun{cancel: cancel, done: make(chan struct{})}
	d.mu.Lock()
	d.planning[r.Name] = pr
	d.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			d.mu.Lock()
			delete(d.planning, r.Name)
			d.wake()
			close(pr.done)
			d.mu.Unlock()
		}()
		fn(ctx)
	}()
}

func (d *Dispatcher) planningRuns() []*planningRun {
	d.mu.Lock()
	defer d.mu.Unlock()
	runs := make([]*planningRun, 0, len(d.planning))
	for _, pr := range d.planning {
		runs = append(runs, pr)
	}
	return runs
}

func (d *Dispatcher) stopPlanning(ctx context.Context) error {
	runs := d.planningRuns()
	for _, pr := range runs {
		pr.cancel()
	}
	for _, pr := range runs {
		select {
		case <-pr.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (d *Dispatcher) removePlanningWS(ctx context.Context, r *Repo, ws string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := d.Workspace.Remove(ctx, ws); err != nil {
		d.logf("%s: removing planning workspace %s: %v", r.Name, ws, err)
	}
}

// preparePlanningWS fetches origin, syncs r's mirror, and clones a fresh
// planning workspace on r's default branch.
func (d *Dispatcher) preparePlanningWS(ctx context.Context, r *Repo) (string, error) {
	ws := planningWS(r)
	if err := r.fetch(ctx); err != nil {
		return "", err
	}
	if err := r.syncMirror(ctx); err != nil {
		return "", err
	}
	if err := d.Workspace.Remove(ctx, ws); err != nil {
		return "", err
	}
	if _, err := d.Workspace.Clone(ctx, r, ws, r.Branch(), r.Branch()); err != nil {
		return "", err
	}
	return ws, nil
}

// planningEnd classifies how planningTurns finished.
type planningEnd int

const (
	planningApplied  planningEnd = iota // accept returned done=true, err=nil
	planningLimit                       // hit a usage limit (res.Err holds *agentrun.LimitError)
	planningStartErr                    // d.start failed
	planningApplyErr                    // accept returned done=true, err!=nil
	planningKilled                      // killed by timeout or shutdown
	planningRejected                    // no usable result
)

// planningTurns can retry from the original brief once while no writes
// have been attempted. accept returns done as soon as validation passes,
// even if applying the result failed.
func (d *Dispatcher) planningTurns(ctx context.Context, model string, spec agent.Spec,
	accept func(raw []byte, session string) (done bool, err error)) (agentrun.Result, planningEnd, error) {
	brief, restarted := spec, false
	var last agentrun.Result
	for turn := 0; ; turn++ {
		res, err := d.planningTurn(ctx, model, spec)
		// A repair that never started did not get to re-read the shared log.
		if err != nil && res.Usage == (agentrun.Usage{}) {
			res.Usage, res.ByModel, res.Model = last.Usage, last.ByModel, last.Model
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return res, planningKilled, nil
		}
		if err != nil {
			return res, planningStartErr, err
		}
		var limit *agentrun.LimitError
		if errors.As(res.Err, &limit) {
			return res, planningLimit, res.Err
		}
		if errors.Is(res.Err, agentrun.ErrLogRead) || errors.Is(res.Err, agentrun.ErrCleanup) {
			return res, planningRejected, res.Err
		}
		if res.Killed {
			return res, planningKilled, nil
		}
		err = cmp.Or(res.Err, pipeline.ErrNoResult)
		if res.Structured != nil && !errors.Is(res.Err, agentrun.ErrSessionNotFound) {
			var done bool
			done, err = accept(res.Structured, res.SessionID)
			if done {
				if err != nil {
					return res, planningApplyErr, err
				}
				return res, planningApplied, nil
			}
		}
		repair := pipeline.NextRepair(res.SessionID, turn, err)
		last = res
		switch {
		case repair.Prompt != "":
			spec.Resume, spec.SessionID, spec.Skill, spec.Prompt = true, res.SessionID, "", repair.Prompt
		case repair.Fresh && !restarted:
			spec, restarted = brief, true
		default:
			return res, planningRejected, err
		}
	}
}

func (d *Dispatcher) planningTurn(ctx context.Context, model string, spec agent.Spec) (agentrun.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, d.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return agentrun.Result{}, err
	}
	run, err := d.start(ctx, model, spec)
	if err != nil {
		if ctx.Err() != nil {
			return agentrun.Result{}, ctx.Err()
		}
		return agentrun.Result{}, err
	}
	killed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		run.Kill()
		close(killed)
	})
	res := run.Wait()
	if !stop() {
		<-killed
	}
	return res, ctx.Err()
}
