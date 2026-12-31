package dispatch

import (
	"context"
	"fmt"
	"os"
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

func (d *Dispatcher) recordRunEvent(r *Repo, ev events.Event) {
	recordEvent(d.logf, r, ev)
}

func recordEvent(logf func(string, ...any), r *Repo, ev events.Event) {
	if err := r.Log.Add(ev); err != nil {
		if logf == nil {
			logf = func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }
		}
		var prefix strings.Builder
		prefix.WriteString(r.Name)
		if ev.Bead != "" {
			prefix.WriteByte(' ')
			prefix.WriteString(ev.Bead)
		}
		if ev.Run != "" {
			prefix.WriteString(": run ")
			prefix.WriteString(ev.Run)
		}
		logf("%s: record %s: %v", prefix.String(), ev.Event, err)
	}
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
			} else {
				res := agent.RecoverResult(be, logPath(r, b.Assignee), d.Now())
				e.Lost = killed || res.Killed || res.Structured == nil
				e.Result = res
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
	d.recordRunEvent(r, ev)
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
