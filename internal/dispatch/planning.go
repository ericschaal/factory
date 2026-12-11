package dispatch

import (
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
	planningRejected                    // result still invalid or missing after pipeline.MaxRepairs
)

// planningTurns runs spec on model for r's active planning round, retrying an
// invalid or missing structured result in the same session up to
// pipeline.MaxRepairs times. accept checks raw and applies it: it returns
// done=true once the result passed checks (with any apply error), or
// done=false with the error to send back on a repair turn.
func (d *Dispatcher) planningTurns(ctx context.Context, model string, spec agent.Spec,
	accept func(raw []byte, session string) (done bool, err error)) (agentrun.Result, planningEnd, error) {
	for turn := 0; ; turn++ {
		res, err := d.planningTurn(ctx, model, spec)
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
		err = errNoResult
		if res.Structured != nil {
			var done bool
			done, err = accept(res.Structured, res.SessionID)
			if done {
				if err != nil {
					return res, planningApplyErr, err
				}
				return res, planningApplied, nil
			}
		}
		if res.Killed {
			return res, planningKilled, nil
		}
		if turn == pipeline.MaxRepairs {
			return res, planningRejected, err
		}
		if errors.Is(err, errNoResult) {
			err = nil
		}
		spec.Resume, spec.SessionID, spec.Skill, spec.Prompt = true, res.SessionID, "", pipeline.RepairPrompt(err)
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
