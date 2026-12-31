package dispatch

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// endRun handles a run whose process ended.
func (d *Dispatcher) endRun(ctx context.Context, lr *liveRun, e pipeline.Exit) {
	d.mu.Lock()
	delete(d.runs, lr.id)
	d.mu.Unlock()
	d.finish(ctx, lr, e)
}

// finish judges the run from the bead's state and applies the outcome. If bd
// cannot be read, the run is put back to be judged on the next tick.
func (d *Dispatcher) finish(ctx context.Context, lr *liveRun, e pipeline.Exit) {
	r := lr.repo
	if e.Result.SessionID != "" {
		lr.session = e.Result.SessionID
	}
	lr.usage = e.Result.Usage
	lr.pricing = e.Result.Price(lr.start.Model)
	after, s, err := r.read(ctx, lr.bead.ID)
	if err != nil {
		d.logf("%s %s: cannot read the bead after run %s, retrying: %v", r.Name, lr.bead.ID, lr.id, err)
		d.retryCompletion(lr, e)
		return
	}
	if errors.Is(e.Result.Err, agentrun.ErrCleanup) {
		if _, err := agent.CleanupStale(ctx, pidPath(r, lr.id)); err != nil {
			d.logf("%s %s: waiting for run %s teardown: %v", r.Name, lr.bead.ID, lr.id, err)
			d.retryCompletion(lr, e)
			return
		}
		e.Lost = true
	}

	if after.Has(beads.DropRequested) {
		d.finishDropped(ctx, lr)
		return
	}
	e.HasJob = lr.job != nil
	e.Resumed = lr.start.Session != "" && lr.repairs == 0
	e.Infra = e.Infra || e.HasJob && pipeline.InfraExit(e.Result.ExitCode, e.Result.Structured != nil)
	switch pipeline.Classify(lr.id, after, e) {
	case pipeline.CheckResult:
		d.finishJob(ctx, lr, after, s, e)
		return
	case pipeline.ResumeFailed:
		if d.stopping {
			return // recovery can settle the claim without starting a new process now
		}
		// The author's session is gone: start fresh from the record and branch,
		// still holding the claim.
		// Keep the failed attempt's log apart, so the fresh run's log is
		// judged on its own.
		err := os.Rename(logPath(r, lr.id), strings.TrimSuffix(logPath(r, lr.id), ".log")+".resume-failed.log")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			d.logf("%s %s: cannot set aside the failed resume's log of run %s: %v", r.Name, lr.bead.ID, lr.id, err)
		}
		lr.start.Session, lr.session = "", ""
		lr.done = make(chan agentrun.Result, 1)
		lr.started, lr.active, lr.timedOut = d.Now(), 0, false
		if err := d.launch(ctx, lr, s); err != nil {
			d.launchFailed(ctx, lr, s, "could not restart after the session was not found", err)
			return
		}
		d.mu.Lock()
		d.runs[lr.id] = lr
		d.mu.Unlock()
		ev := lr.event()
		ev.Title = after.Title
		ev.Event, ev.Detail, ev.Usage = events.RunRetried, "author session not found, fresh session", nil
		d.recordBeadEvent(r, ev)
		return // the new process owns the pid file
	case pipeline.Interrupted:
		// The record's session is what the next run resumes: only an
		// implement run's, whose work is in the bead's workspace.
		if lr.start.Skill != runrec.SkillImplement {
			lr.session = ""
		}
		d.finishInterrupted(ctx, lr, s, e.Result.Err, e.Infra)
		if limit, ok := errors.AsType[*agentrun.LimitError](e.Result.Err); ok {
			d.pauseForLimit(lr.start.Model, limit)
		}
	case pipeline.Failed:
		d.finishFailed(ctx, lr, s, e, "")
	case pipeline.ClaimLost:
		d.claimLost(lr)
	}
	d.cleanupRun(lr)
}

// finishDropped ends a run on a bead the lead asked to drop: nothing it did
// is applied, no failure is counted and the lead hears nothing. Its claim is
// freed, guarded on the run still holding it; when it still held the claim,
// its workspace is removed so the next tick drops the bead. On beads.ErrGuard
// (the claim was already cleared or taken over) the workspace is left alone,
// and the run's end is still logged. Any other error leaves the claim for
// recover to end the same way without logging an end.
func (d *Dispatcher) finishDropped(ctx context.Context, lr *liveRun) {
	r := lr.repo
	defer d.cleanupRun(lr)
	err := d.unclaim(ctx, lr)
	if err != nil && !errors.Is(err, beads.ErrGuard) {
		d.logf("%s %s: release dropped run %s, recover retries: %v", r.Name, lr.bead.ID, lr.id, err)
		return
	}
	// On ErrGuard the claim is not this run's, so the workspace is not
	// either.
	if err == nil && len(d.runsOn(r, lr.bead.ID)) == 0 {
		if err := d.removeBeadWorkspace(ctx, r, lr.bead.ID); err != nil {
			d.logf("%s %s: removing the dropped bead's workspace: %v", r.Name, lr.bead.ID, err)
		}
	}
	ev := lr.event()
	ev.Event, ev.Detail = events.RunEnded, "stopped: the lead asked to drop it"
	d.recordBeadEvent(r, ev)
}

// unclaim puts the bead back to open without a record, guarded on the run
// still holding the claim (else beads.ErrGuard).
func (d *Dispatcher) unclaim(ctx context.Context, lr *liveRun) error {
	u := beads.Update{IfAssignee: beads.Ptr(lr.id), Status: beads.StatusOpen, Assignee: beads.Ptr("")}
	return lr.repo.BD.Update(ctx, lr.bead.ID, lr.id, u)
}

// launchFailed handles a process that never started. When LaunchFailure finds it
// no fault of the run, the claim is freed with no record, so the state
// (failures, the session to resume) stays as it was and a later tick starts
// the bead again; a claim bd could not free is left for recover. A failure
// of the container runtime is recorded, so consecutive runtime failures are
// counted. Otherwise the run failed: why says what the dispatcher was doing.
func (d *Dispatcher) launchFailed(ctx context.Context, lr *liveRun, s pipeline.State, why string, err error) {
	r := lr.repo
	d.logf("%s %s: could not start: %v", r.Name, lr.bead.ID, err)
	if errors.Is(err, agentrun.ErrCleanup) {
		return // recovery can proceed when the runner's ownership record is cleared
	}
	defer d.cleanupRun(lr)
	if pipeline.LaunchFailure(err) != pipeline.Interrupted {
		d.finishFailed(ctx, lr, s, pipeline.Exit{}, why+": "+err.Error())
		return
	}
	if errors.Is(err, pipeline.ErrInfra) {
		// The record keeps the stopped run to resume, as no record would.
		lr.session = ""
		if s.Stopped != nil {
			lr.start.Model, lr.session = s.Stopped.Model, s.Stopped.Session
		}
		d.finishInterrupted(ctx, lr, s, err, true)
		return
	}
	if err := d.unclaim(ctx, lr); err != nil && !errors.Is(err, beads.ErrGuard) {
		d.logf("%s %s: release run %s that did not start, recover retries: %v", r.Name, lr.bead.ID, lr.id, err)
		return
	}
	ev := lr.event()
	ev.Event, ev.Detail = events.RunEnded, "not started: "+pipeline.OneLine(err.Error(), 160)+"; not counted as a failure"
	d.recordBeadEvent(r, ev)
}

// finishInterrupted records an interruption against the state the run holds.
func (d *Dispatcher) finishInterrupted(ctx context.Context, lr *liveRun, s pipeline.State, err error, infra bool) {
	w, event, detail := pipeline.InterruptedRun{
		State: s, Err: err, Infra: infra, Log: logPath(lr.repo, lr.id),
	}.Record()
	d.releaseRun(ctx, lr, s, w, event, detail)
}

// finishFailed records a crash or timeout against the state the run holds.
func (d *Dispatcher) finishFailed(ctx context.Context, lr *liveRun, s pipeline.State, e pipeline.Exit, why string) {
	w, event, detail := pipeline.FailedRun{
		State: s, Exit: e, Why: why, Timeout: d.Timeout,
		Skill: lr.start.Skill, Stage: lr.bead.Stage(), Log: logPath(lr.repo, lr.id),
	}.Record()
	d.releaseRun(ctx, lr, s, w, event, detail)
}

// releaseRun records an interruption or failure. Only a committed question
// has a live answer button, and only its owner may announce the outcome.
func (d *Dispatcher) releaseRun(ctx context.Context, lr *liveRun, s pipeline.State, w runrec.Write, event, detail string) {
	r := lr.repo
	w.Run, w.Model, w.Session = lr.id, lr.start.Model, lr.session
	w.PR, w.Started, w.Ended = s.PR, lr.started, d.Now()
	w.Outcome = w.Mode
	kind := pipeline.MoveRelease
	if w.Question != nil {
		w.Outcome = beads.NeedsHuman
		kind = pipeline.MoveEscalate
	}
	u, _, err := lifecycleMove(lr.bead, s, pipeline.LifecycleAction{Kind: kind})
	if err != nil {
		d.logf("%s %s: release: %v", r.Name, lr.bead.ID, err)
		return
	}
	released, err := d.releaseTo(ctx, lr, s, u, &w)
	if err != nil {
		d.logf("%s %s: release: %v", r.Name, lr.bead.ID, err)
		return
	}
	if !released {
		return
	}
	ev := lr.event()
	ev.Event, ev.Detail = event, detail
	d.recordBeadEvent(r, ev)
	if w.Question != nil {
		d.escalated(ctx, r, lr.bead, notify.Failed, w.Question, s.PR)
	}
}
