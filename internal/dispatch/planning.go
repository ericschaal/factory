package dispatch

import (
	"context"
	"errors"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/pipeline"
)

// planningRun is a planning round (backlog refinement or replan) going: its
// current agent run, once started.
type planningRun struct{ run agent.Run }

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

// startPlanning registers a planning round for r and runs fn in a goroutine,
// removing the registration before marking planningWG done.
func (d *Dispatcher) startPlanning(r *Repo, fn func(context.Context)) {
	d.mu.Lock()
	d.planning[r.Name] = &planningRun{}
	d.mu.Unlock()
	d.planningWG.Add(1)
	go func() {
		defer d.planningWG.Done()
		defer func() {
			d.mu.Lock()
			delete(d.planning, r.Name)
			d.mu.Unlock()
		}()
		fn(context.Background())
	}()
}

// stopPlanning stops the planning rounds going and waits for each to end
// itself in the event log, so a restart does not leave one that blocks the
// next.
func (d *Dispatcher) stopPlanning() {
	d.mu.Lock()
	for _, pr := range d.planning {
		if pr.run != nil {
			go pr.run.Kill()
		}
	}
	d.mu.Unlock()
	d.planningWG.Wait()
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
	if _, err := d.Workspace.Clone(ctx, r, ws, r.Cfg.Repo.DefaultBranch, r.Cfg.Repo.DefaultBranch); err != nil {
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
func (d *Dispatcher) planningTurns(ctx context.Context, r *Repo, model string, spec agent.Spec,
	accept func(raw []byte, session string) (done bool, err error)) (agentrun.Result, planningEnd, error) {
	for turn := 0; ; turn++ {
		run, err := d.start(ctx, model, spec)
		if err != nil {
			return agentrun.Result{}, planningStartErr, err
		}
		d.mu.Lock()
		if pr := d.planning[r.Name]; pr != nil {
			pr.run = run
		}
		d.mu.Unlock()
		stop := time.AfterFunc(d.Timeout, run.Kill)
		res := run.Wait()
		stop.Stop()
		var limit *agentrun.LimitError
		if errors.As(res.Err, &limit) {
			return res, planningLimit, res.Err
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
