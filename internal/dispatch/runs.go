package dispatch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// liveRun is a run this dispatcher started and has not reaped.
type liveRun struct {
	id       string
	repo     *Repo
	bead     *beads.Bead
	start    pipeline.Start
	session  string // the session it resumes, else the one its last ended turn reported
	run      agent.Run
	started  time.Time
	active   time.Duration // time awake: sleep does not count toward the timeout
	timedOut bool
	dropped  bool // stopped for a drop request
	done     chan agentrun.Result
	pending  *pipeline.Exit // agent exited; the bead update is waiting to retry
	job      job            // the run's input, and how its result is checked and applied
	repairs  int            // repair turns so far
	problem  string         // the problem its result reported, once logged
	usage    agentrun.Usage // what its log shows so far, for the event that ends it
}

// spent is what the run used, nil when its log shows nothing.
func (lr *liveRun) spent() *agentrun.Usage {
	if lr.usage == (agentrun.Usage{}) {
		return nil
	}
	u := lr.usage
	return &u
}

// event is an event for lr, with its bead, run, model, log link and spend
// filled in.
func (lr *liveRun) event() events.Event {
	return events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model,
		Link: logPath(lr.repo, lr.id), Usage: lr.spent()}
}

func runsDir(r *Repo) string            { return filepath.Join(r.Path, ".factory", "runs") }
func logPath(r *Repo, id string) string { return filepath.Join(runsDir(r), id+".log") }
func pidPath(r *Repo, id string) string { return filepath.Join(runsDir(r), id+".pid") }

// superviseRuns advances each run's awake time, kills runs past the timeout,
// and reaps the ones that ended.
func (d *Dispatcher) superviseRuns(ctx context.Context) {
	now := d.Now()
	delta := time.Duration(0)
	if !d.lastTick.IsZero() {
		delta = now.Sub(d.lastTick)
		// A long gap is the laptop waking up, not work time.
		if longest := 2 * d.Interval; delta > longest {
			delta = longest
		}
	}
	d.lastTick = now
	for _, lr := range d.liveRuns() {
		if d.reapRun(ctx, lr) {
			continue
		}
		lr.active += delta
		if !lr.timedOut && lr.active > d.Timeout {
			lr.timedOut = true
			d.logf("%s %s: timed out after %s, stopping", lr.repo.Name, lr.bead.ID, d.Timeout)
			go lr.run.Kill()
		}
	}
}

// reapRuns ends the runs whose process has ended.
func (d *Dispatcher) reapRuns(ctx context.Context) {
	for _, lr := range d.liveRuns() {
		d.reapRun(ctx, lr)
	}
}

func (d *Dispatcher) reapRun(ctx context.Context, lr *liveRun) bool {
	if lr.pending != nil {
		e := *lr.pending
		lr.pending = nil
		d.endRun(ctx, lr, e)
		return true
	}
	select {
	case res := <-lr.done:
		d.endRun(ctx, lr, pipeline.Exit{Result: res, TimedOut: lr.timedOut && res.Killed})
		return true
	default:
		return false
	}
}

func (d *Dispatcher) liveRuns() []*liveRun {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]*liveRun, 0, len(d.runs))
	for _, lr := range d.runs {
		out = append(out, lr)
	}
	return out
}

// runOf is the live run that holds b's claim, or nil.
func (d *Dispatcher) runOf(r *Repo, b *beads.Bead) *liveRun {
	for _, lr := range d.liveIn(r) {
		if lr.bead.ID == b.ID && lr.id == b.Assignee {
			return lr
		}
	}
	return nil
}

// runsOn is every live run of this dispatcher in r on bead id, whether or not
// it still holds the bead's claim.
func (d *Dispatcher) runsOn(r *Repo, id string) []*liveRun {
	var out []*liveRun
	for _, lr := range d.liveIn(r) {
		if lr.bead.ID == id {
			out = append(out, lr)
		}
	}
	return out
}

func (d *Dispatcher) liveIn(r *Repo) []*liveRun {
	var out []*liveRun
	for _, lr := range d.liveRuns() {
		if lr.repo == r {
			out = append(out, lr)
		}
	}
	return out
}

// freeSlots returns the free run slots globally and in r, counting both live
// bead runs and planning rounds.
func (d *Dispatcher) freeSlots(r *Repo) pipeline.Slots {
	d.mu.Lock()
	defer d.mu.Unlock()
	inRepo := 0
	for _, lr := range d.runs {
		if lr.repo == r {
			inRepo++
		}
	}
	planInRepo := 0
	if _, ok := d.planning[r.Name]; ok {
		planInRepo = 1
	}
	return pipeline.Slots{
		Global: d.Global().Cap - len(d.runs) - len(d.planning),
		Repo:   d.Global().RepoCap - inRepo - planInRepo,
	}
}

// hasFreeSlot reports whether a run slot is free globally and in r.
func (d *Dispatcher) hasFreeSlot(r *Repo) bool {
	s := d.freeSlots(r)
	return s.Global > 0 && s.Repo > 0
}

// heartbeat keeps each live run's claim lease fresh. It runs as the run's
// actor: only the holder may heartbeat, and a lease that expired while the
// laptop slept is renewed (checked against bd 1.3.4).
func (d *Dispatcher) heartbeat(ctx context.Context, r *Repo) {
	for _, lr := range d.liveIn(r) {
		if err := r.BD.Heartbeat(ctx, lr.bead.ID, lr.id); err != nil {
			// The run may already have released the bead; the reap will tell.
			continue
		}
	}
}

// recover reaps claims held by factory runs this dispatcher is not running:
// left behind by a restart or a crash. A leftover process is stopped first.
// Only claims with the factory's run-id prefix are touched, so a run started
// by hand is left alone. It reports whether it reaped any.
func (d *Dispatcher) recover(ctx context.Context, r *Repo, inProgress []beads.Bead) bool {
	reaped := false
	live := map[string]bool{}
	for _, lr := range d.liveIn(r) {
		live[lr.id] = true
	}
	for i := range inProgress {
		b := &inProgress[i]
		if !strings.HasPrefix(b.Assignee, runrec.RunPrefix) || live[b.Assignee] {
			continue
		}
		killed, err := agent.CleanupStale(ctx, pidPath(r, b.Assignee))
		if err != nil {
			d.logf("%s %s: cannot confirm that leftover run %s stopped: %v", r.Name, b.ID, b.Assignee, err)
			continue
		}
		if killed {
			d.logf("%s %s: stopped leftover run %s", r.Name, b.ID, b.Assignee)
		}
		lr := &liveRun{id: b.Assignee, repo: r, bead: b, started: b.StartedAt}
		e := pipeline.Exit{Lost: true}
		// A run that ended before the restart left its result in its log:
		// apply it rather than throw the work away. Its provider's backend
		// reads the log. A lost run keeps what it used and its session, so the
		// next run can resume it; its job cleans up after it either way.
		if j, model := loadJob(r, b.Assignee); j != nil {
			lr.job = j
			lr.start = pipeline.Start{Skill: j.skill(), Mode: j.mode(), Model: model}
			provider, _ := agentrun.Split(model)
			if be, err := d.providerBackend(provider); err != nil {
				d.logf("%s %s: cannot read the log of run %s: model %q: %v", r.Name, b.ID, b.Assignee, model, err)
			} else if res := agent.RecoverResult(be, logPath(r, b.Assignee), d.Now()); killed || res.Killed || res.Structured == nil {
				e.Result = agentrun.Result{Usage: res.Usage, SessionID: res.SessionID}
				if errors.Is(res.Err, agentrun.ErrLogRead) {
					e.Result.Err = res.Err
				}
			} else {
				e = pipeline.Exit{Result: res}
			}
		}
		d.finish(ctx, lr, e)
		reaped = true
	}
	return reaped
}

// startRun claims a bead and launches its run, unless a drop was requested
// since the tick listed it.
func (d *Dispatcher) startRun(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.Start, st pipeline.State) {
	if d.dropRequestedNow(ctx, r, b.ID) {
		return
	}
	id := newID(runrec.RunPrefix, d.Now())
	if err := r.BD.Claim(ctx, b.ID, id); err != nil {
		d.logf("%s %s: claim failed: %v", r.Name, b.ID, err)
		return
	}
	lr := &liveRun{id: id, repo: r, bead: b, start: s, started: d.Now(), done: make(chan agentrun.Result, 1)}
	// Logged before the launch, so a launch that fails still counts as the
	// model's latest start and the next pick rotates past it.
	ev := lr.event()
	ev.Event, ev.Detail = events.RunStarted, fmt.Sprintf("%s %s", s.Skill, s.Mode)
	_ = r.Log.Add(ev)
	if err := d.launch(ctx, lr, st); err != nil {
		d.launchFailed(ctx, lr, st, pipeline.Exit{}, "the dispatcher could not start the run", err)
		return
	}
	d.mu.Lock()
	d.runs[id] = lr
	d.mu.Unlock()
}

// launch prepares the run's input and working directory, writes its brief,
// and starts the agent: in the session the start names, else a new one.
func (d *Dispatcher) launch(ctx context.Context, lr *liveRun, s pipeline.State) error {
	j, err := d.prepare(ctx, lr, s)
	if err != nil {
		return err
	}
	lr.job = j
	lr.session = lr.start.Session
	resume := lr.session != ""
	spec, err := d.spec(ctx, lr, "", true, resume)
	if err != nil {
		return err
	}
	spec.Skill = j.skill()
	return d.startAgent(ctx, lr, spec)
}

// startAgent starts the run's agent process.
func (d *Dispatcher) startAgent(ctx context.Context, lr *liveRun, spec agent.Spec) error {
	run, err := d.start(ctx, lr.start.Model, spec)
	if err != nil {
		return err
	}
	lr.run = run
	done := lr.done
	go func() {
		done <- run.Wait()
		select { // wake Run; a wake already pending covers this one
		case d.exited <- struct{}{}:
		default:
		}
	}()
	return nil
}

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
	var limit *agentrun.LimitError
	isLimit := errors.As(e.Result.Err, &limit)
	if errors.Is(e.Result.Err, agentrun.ErrLogRead) {
		e.Lost = true
	}
	e.Infra = e.Infra || lr.job != nil && pipeline.InfraExit(e.Result.ExitCode, e.Result.Structured != nil)
	if lr.job != nil && after.Status == beads.StatusInProgress && after.Assignee == lr.id &&
		!e.TimedOut && !e.Lost && !e.Infra && !isLimit && !errors.Is(e.Result.Err, agentrun.ErrSessionNotFound) {
		d.finishJob(ctx, lr, after, s, e)
		return
	}
	o := pipeline.Classify(lr.id, after, s, e)
	dur := d.Now().Sub(lr.started).Round(time.Second)
	ev := lr.event()
	ev.Title = after.Title
	switch o.Kind {
	case pipeline.ResumeFailed:
		if d.stopping {
			return // recovery can settle the claim without starting a new process now
		}
		// The author's session is gone: start fresh from the record and branch,
		// still holding the claim.
		// Keep the failed attempt's log apart, so the fresh run's log is
		// judged on its own.
		_ = os.Rename(logPath(r, lr.id), strings.TrimSuffix(logPath(r, lr.id), ".log")+".resume-failed.log")
		lr.start.Session = ""
		lr.done = make(chan agentrun.Result, 1)
		lr.started, lr.active, lr.timedOut = d.Now(), 0, false
		if err := d.launch(ctx, lr, s); err != nil {
			d.launchFailed(ctx, lr, s, e, "could not restart after the session was not found", err)
			return
		}
		d.mu.Lock()
		d.runs[lr.id] = lr
		d.mu.Unlock()
		ev.Event, ev.Detail, ev.Usage = events.RunRetried, "author session not found, fresh session", nil
		_ = r.Log.Add(ev)
		return // the new process owns the pid file
	case pipeline.Interrupted:
		// The record's session is what the next run resumes: only an
		// implement run's, whose work is in the bead's workspace.
		if lr.start.Skill != runrec.SkillImplement {
			lr.session = ""
		}
		if e.Infra && !isLimit {
			d.infraInterrupted(ctx, lr, s, "docker could not run the agent (exit 125); see "+logPath(r, lr.id))
			return
		}
		why := "the dispatcher stopped while it ran"
		if isLimit {
			why = "usage limit: " + limit.Line
		} else if errors.Is(e.Result.Err, agentrun.ErrLogRead) || errors.Is(e.Result.Err, agentrun.ErrCleanup) {
			why = oneLine(e.Result.Err.Error(), 300)
		}
		d.releaseRun(ctx, lr, s, beads.StatusOpen, runrec.ModeInterrupted, "interrupted ("+why+"); not counted as a failure", nil, false)
		ev.Event, ev.Detail = events.RunEnded, "interrupted: "+why
		_ = r.Log.Add(ev)
		if isLimit {
			d.pauseForLimit(lr.start.Model, limit)
		}
	case pipeline.Failed:
		d.finishFailed(ctx, lr, e, "")
	case pipeline.Escalated:
		ev.Event, ev.Detail = events.RunEnded, fmt.Sprintf("needs-human after %s", dur)
		_ = r.Log.Add(ev)
		d.escalated(ctx, r, after, notify.Decision, s.Question, s.PR)
	case pipeline.Advanced:
		ev.Event, ev.Detail = events.RunEnded, fmt.Sprintf("%s after %s", after.Stage(), dur)
		_ = r.Log.Add(ev)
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
	_ = r.Log.Add(ev)
}

// unclaim puts the bead back to open without a record, guarded on the run
// still holding the claim (else beads.ErrGuard).
func (d *Dispatcher) unclaim(ctx context.Context, lr *liveRun) error {
	u := beads.Update{IfAssignee: beads.Ptr(lr.id), Status: beads.StatusOpen, Assignee: beads.Ptr("")}
	return lr.repo.BD.Update(ctx, lr.bead.ID, lr.id, u)
}

// launchFailed ends a run whose launch failed with err, after a run that
// ended with e, on a bead with state s. When pipeline.LaunchFailure finds it
// no fault of the run, the claim is freed with no record, so the state
// (failures, the session to resume) stays as it was and a later tick starts
// the bead again; a claim bd could not free is left for recover. A failure
// of the container runtime is recorded, so infraInterrupted can count it.
// Otherwise the run failed: why says what the dispatcher was doing.
func (d *Dispatcher) launchFailed(ctx context.Context, lr *liveRun, s pipeline.State, e pipeline.Exit, why string, err error) {
	r := lr.repo
	d.logf("%s %s: could not start: %v", r.Name, lr.bead.ID, err)
	if errors.Is(err, agentrun.ErrCleanup) {
		return // recovery can proceed when the runner's ownership record is cleared
	}
	defer d.cleanupRun(lr)
	if pipeline.LaunchFailure(err) != pipeline.Interrupted {
		d.finishFailed(ctx, lr, e, why+": "+err.Error())
		return
	}
	if errors.Is(err, pipeline.ErrInfra) {
		// The record keeps the stopped run to resume, as no record would.
		lr.session = ""
		if s.Stopped != nil {
			lr.start.Model, lr.session = s.Stopped.Model, s.Stopped.Session
		}
		d.infraInterrupted(ctx, lr, s, "docker could not ready the run: "+oneLine(err.Error(), 300))
		return
	}
	if err := d.unclaim(ctx, lr); err != nil && !errors.Is(err, beads.ErrGuard) {
		d.logf("%s %s: release run %s that did not start, recover retries: %v", r.Name, lr.bead.ID, lr.id, err)
		return
	}
	ev := lr.event()
	ev.Event, ev.Detail = events.RunEnded, "not started: "+oneLine(err.Error(), 160)+"; not counted as a failure"
	_ = r.Log.Add(ev)
}

// infraInterrupted frees the claim of a run the container runtime failed,
// as why says: interrupted and not counted as a failure, to be tried again,
// until pipeline.InfraQuestion finds it has happened too often in a row and
// the lead is asked.
func (d *Dispatcher) infraInterrupted(ctx context.Context, lr *liveRun, s pipeline.State, why string) {
	r := lr.repo
	ev := lr.event()
	ev.Event = events.RunEnded
	if q := pipeline.InfraQuestion(s.Infra+1, why); q != nil {
		q = d.releaseRun(ctx, lr, s, beads.StatusBlocked, runrec.ModeInterrupted, why, q, true)
		ev.Detail = fmt.Sprintf("interrupted: %s; %d in a row → needs-human", why, s.Infra+1)
		_ = r.Log.Add(ev)
		d.escalated(ctx, r, lr.bead, notify.Failed, q, s.PR)
		return
	}
	d.releaseRun(ctx, lr, s, beads.StatusOpen, runrec.ModeInterrupted, "interrupted ("+why+"); not counted as a failure", nil, true)
	ev.Detail = "interrupted: " + why + "; not counted as a failure"
	_ = r.Log.Add(ev)
}

// finishFailed records a crash or timeout and retries once; the second
// failure in a row goes to the lead. When bd cannot be read, the claim is
// left for recover to finish on a later tick.
func (d *Dispatcher) finishFailed(ctx context.Context, lr *liveRun, e pipeline.Exit, why string) {
	r := lr.repo
	_, s, err := r.read(ctx, lr.bead.ID)
	if err != nil {
		d.logf("%s %s: cannot read the bead to record the failed run %s; recover retries: %v", r.Name, lr.bead.ID, lr.id, err)
		return
	}
	after := lr.bead
	o := pipeline.Classify(lr.id, &beads.Bead{ID: after.ID, Status: beads.StatusInProgress, Assignee: lr.id}, s, e)
	cause := why // for the lead, without the run's last message
	if why == "" {
		why, cause = "the run ended without the outcome contract", "it stopped without reporting a result"
		if e.TimedOut {
			why = fmt.Sprintf("the run was stopped at the %s timeout; its branch is kept", d.Timeout)
			cause = fmt.Sprintf("it ran past the %s time limit", d.Timeout)
		}
		if e.Result.Text != "" {
			why += ". Its last message: " + oneLine(e.Result.Text, 300)
		}
	}
	ev := lr.event()
	if o.Escalate {
		q := &contract.Question{
			Proposal: "It stopped twice before finishing; last time " + oneLine(cause, 120) + ". I'll try again in a fresh run.",
			Ask:      fmt.Sprintf("%s failed twice in a row at %s: %s. The run log is %s.", lr.start.Skill, after.Stage(), oneLine(why, 300), logPath(r, lr.id)),
			Options: []contract.Option{
				{Choice: "Try again in a fresh run", Consequence: "the bead goes back to work as it is."},
				{Choice: "Read the run log, then reply with what to change", Consequence: "the next run follows your words.", Lead: contract.LeadActs},
			},
			Pick: "A", Why: "the cause is not known without the log, and a fresh run costs only time.",
		}
		q = d.releaseRun(ctx, lr, s, beads.StatusBlocked, o.Mode, why, q, false)
		ev.Event, ev.Detail = events.RunCrashed, fmt.Sprintf("%s, failure %d → needs-human", o.Mode, o.Failures)
		_ = r.Log.Add(ev)
		d.escalated(ctx, r, after, notify.Failed, q, s.PR)
		return
	}
	d.releaseRun(ctx, lr, s, beads.StatusOpen, o.Mode, why+" Retrying once in a fresh run.", nil, false)
	ev.Event, ev.Detail = events.RunRetried, fmt.Sprintf("%s, failure %d → retry", o.Mode, o.Failures)
	_ = r.Log.Add(ev)
}

// releaseRun frees the claim of a run that left no result, with the
// dispatcher's record of why (mode), marked when the container runtime was
// why (infra): to open, or blocked with needs-human and the question. It is guarded by the run id, so it writes nothing, the
// record included, once the claim is gone: a failure is never counted twice.
// It returns question as asked, with its id.
func (d *Dispatcher) releaseRun(ctx context.Context, lr *liveRun, s pipeline.State, status, mode, handoff string, question *contract.Question, infra bool) *contract.Question {
	r := lr.repo
	w := runrec.Write{Run: lr.id, Mode: mode, Model: lr.start.Model, Session: lr.session, Outcome: mode,
		PR: s.PR, Started: lr.started, Ended: d.Now(), Handoff: handoff, Question: question, Infra: infra}
	kind := pipeline.MoveRelease
	if status == beads.StatusBlocked {
		w.Outcome = beads.NeedsHuman
		kind = pipeline.MoveEscalate
	}
	u, _, err := lifecycleMove(lr.bead, s, pipeline.LifecycleAction{Kind: kind})
	if err != nil {
		d.logf("%s %s: release: %v", r.Name, lr.bead.ID, err)
		return w.Question
	}
	u.IfAssignee, u.Assignee = beads.Ptr(lr.id), beads.Ptr("")
	if err := d.commit(ctx, r, lr.bead.ID, lr.id, s, &w, u); err != nil && !errors.Is(err, beads.ErrGuard) {
		d.logf("%s %s: release: %v", r.Name, lr.bead.ID, err)
	}
	return w.Question
}

// pauseForLimit stops new runs on the models limit's scopes cover (see
// pipeline.ScopeLimits) until it resets, or for an hour when the reset time
// is unknown (the next start is the probe). Runs on other scopes go on
// starting.
func (d *Dispatcher) pauseForLimit(model string, limit *agentrun.LimitError) {
	until := limit.Reset
	if until.IsZero() || until.Before(d.Now()) {
		until = d.Now().Add(LimitProbe)
	}
	set := pipeline.ScopeLimits(model, limit, until)
	// A probe going for one of these scopes asked before this run's answer:
	// stopped before the update below, it cannot lift what the run found.
	d.mu.Lock()
	for s := range set {
		if cancel := d.probes[s]; cancel != nil {
			cancel()
		}
	}
	d.mu.Unlock()
	c, err := d.Control.Update(func(c *config.Control) {
		if c.Limits == nil {
			c.Limits = map[string]config.Limit{}
		}
		for s, l := range set {
			if c.Limits[s].Until.Before(until) {
				c.Limits[s] = l
			}
		}
	})
	if err != nil {
		d.logf("control state: %v", err)
		return
	}
	scopes := slices.Sorted(maps.Keys(set))
	d.mu.Lock()
	for _, s := range scopes {
		d.probedAt[s] = d.Now()
	}
	d.mu.Unlock()
	for _, s := range scopes {
		for _, r := range d.Repos {
			_ = r.Log.Add(events.Event{Event: events.FactoryPaused, Detail: s + " usage limit until " + c.Limits[s].Until.Local().Format("15:04")})
		}
	}
}

// Shutdown applies the results of runs that already ended, then stops every
// live run and puts its bead back. Interrupted runs are not failures. Plans,
// refinement rounds and usage-limit probes going are stopped too, and each
// ends itself.
func (d *Dispatcher) Shutdown() {
	d.stopping = true
	defer func() { d.stopping = false }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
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
		d.endRun(ctx, lr, pipeline.Exit{Result: res, TimedOut: lr.timedOut && res.Killed, Lost: res.Killed && !lr.timedOut})
	}
	if err := d.stopPlanning(ctx); err != nil {
		d.logf("waiting for planning rounds to stop: %v", err)
	}
	d.stopProbes()
}

// oneLine collapses whitespace in s and cuts it to n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return s
}
