package dispatch

import (
	"context"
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

// planningTurns runs a round's turns until pipeline ends it. accept returns
// done as soon as validation passes, even if applying the result failed.
func (d *Dispatcher) planningTurns(ctx context.Context, model string, spec agent.Spec,
	accept func(raw []byte, session string) (done bool, err error)) (agentrun.Result, pipeline.PlanningEnd, error) {
	brief, restarted := spec, false
	var last agentrun.Result
	for repairs := 0; ; repairs++ {
		turn := d.planningTurn(ctx, model, spec)
		res := turn.Result
		// A repair that never started did not get to re-read the shared log.
		if (turn.StartErr != nil || turn.CtxErr != nil) && res.Usage == (agentrun.Usage{}) {
			res.Usage, res.ByModel, res.Model = last.Usage, last.ByModel, last.Model
		}
		end, usable, err := pipeline.AfterPlanningTurn(turn)
		if end != "" {
			return res, end, err
		}
		var done bool
		if usable {
			done, err = accept(res.Structured, res.SessionID)
		}
		end, repair := pipeline.AfterPlanningAccept(pipeline.PlanningAccept{
			Done: done, Err: err, Session: res.SessionID, Repairs: repairs, Restarted: restarted,
		})
		if end != "" {
			return res, end, err
		}
		last = res
		if repair.Fresh {
			spec, restarted = brief, true
		} else {
			spec.Resume, spec.SessionID, spec.Skill, spec.Prompt = true, res.SessionID, "", repair.Prompt
		}
	}
}

func (d *Dispatcher) planningTurn(ctx context.Context, model string, spec agent.Spec) pipeline.PlanningTurn {
	ctx, cancel := context.WithTimeout(ctx, d.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return pipeline.PlanningTurn{CtxErr: err}
	}
	run, err := d.start(ctx, model, spec)
	if err != nil {
		return pipeline.PlanningTurn{StartErr: err, CtxErr: ctx.Err()}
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
	return pipeline.PlanningTurn{Result: res, CtxErr: ctx.Err()}
}
