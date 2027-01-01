package dispatch

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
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
	pricing  *agentrun.Pricing
	usage    agentrun.Usage // what its log shows so far, for the event that ends it

	heartbeatFailed string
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
	return events.Event{Bead: lr.bead.ID, Title: lr.bead.Title, Run: lr.id, Model: lr.start.Model, Mode: lr.start.Mode,
		Link: logPath(lr.repo, lr.id), Usage: lr.spent(), Pricing: lr.pricing}
}

func runsDir(r *Repo) string            { return filepath.Join(r.Path, ".factory", "runs") }
func logPath(r *Repo, id string) string { return filepath.Join(runsDir(r), id+".log") }
func pidPath(r *Repo, id string) string { return filepath.Join(runsDir(r), id+".pid") }

// superviseRuns advances each run's awake time, kills runs past the timeout,
// and reaps the ones that ended.
func (d *Dispatcher) superviseRuns(ctx context.Context) {
	now := d.Now()
	delta := pipeline.AwakeDelta(d.lastTick, now, d.Interval)
	d.lastTick = now
	for _, lr := range d.liveRuns() {
		if d.reapRun(ctx, lr) {
			continue
		}
		lr.active += delta
		if pipeline.ShouldTimeoutRun(lr.active, d.Timeout, lr.timedOut) {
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
		err := r.BD.Heartbeat(ctx, lr.bead.ID, lr.id)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			lr.heartbeatFailed = ""
			continue
		}
		if msg := err.Error(); msg != lr.heartbeatFailed {
			d.logf("%s %s: heartbeat failed for run %s: %s", r.Name, lr.bead.ID, lr.id, pipeline.OneLine(msg, len(msg)))
			lr.heartbeatFailed = msg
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
		var res agentrun.Result
		// A run that ended before the restart left its result in its log:
		// apply it rather than throw the work away. Its provider's backend
		// reads the log. A lost run keeps what it used and its session, so the
		// next run can resume it; its job cleans up after it either way.
		if j, model, err := loadJob(r, b.Assignee); err != nil {
			d.logf("%s %s: cannot load saved job for run %s: %v", r.Name, b.ID, b.Assignee, err)
		} else if j != nil {
			lr.job = j
			lr.start = pipeline.Start{Skill: j.skill(), Mode: j.mode(), Model: model}
			provider, _ := agentrun.Split(model)
			if be, err := d.providerBackend(provider); err != nil {
				d.logf("%s %s: cannot read the log of run %s: model %q: %v", r.Name, b.ID, b.Assignee, model, err)
			} else {
				res = agent.RecoverResult(be, logPath(r, b.Assignee), d.Now())
			}
		}
		d.finish(ctx, lr, pipeline.RecoveryExit(res, killed))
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
	d.recordBeadEvent(r, ev)
	if err := d.launch(ctx, lr, st); err != nil {
		d.launchFailed(ctx, lr, st, "the dispatcher could not start the run", err)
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
	spec, err := d.spec(ctx, lr, "")
	if err != nil {
		return err
	}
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
		d.wake()
	}()
	return nil
}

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
