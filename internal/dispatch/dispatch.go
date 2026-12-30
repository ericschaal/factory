// Package dispatch is the dispatcher: one long-running process that keeps
// beads moving. It holds no state of its own. Each tick it observes the beads,
// asks package pipeline what to do with each, and carries that out:
//
//	tick
//	 ├─ control   pause, cap, usage-limit resume
//	 ├─ runs      time out, reap finished runs, heartbeat live ones
//	 │            (a run's exit also starts a tick, so this is prompt)
//	 └─ per repo
//	     ├─ recover  claims held by runs that no longer exist
//	     ├─ drop     carry out the lead's drop requests
//	     ├─ observe  one View per pipeline bead (bd and its state, PR, CI, git)
//	     ├─ decide   pipeline.Decide per bead, pipeline.MergeLine for stage:merge
//	     ├─ act      moves, escalations, branch updates, merges, post-merge
//	     ├─ start    pipeline.Schedule under the caps, then claim and launch
//	     └─ clean    workspaces and branches closed beads left (pipeline.LeftoverWorkspaces, LeftoverBranches)
package dispatch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// GitHub is what the dispatcher needs from GitHub. *github.Client implements
// it; tests use a fake.
type GitHub interface {
	PR(ctx context.Context, ref string) (*github.PR, error)
	FindPR(ctx context.Context, branch string) (*github.PR, error)
	Merge(ctx context.Context, number int, method, head string) error
	UpdateBranch(ctx context.Context, number int) error
	EmptyCommit(ctx context.Context, branch, head, message string) (string, error)
	ClosePR(ctx context.Context, number int, comment string) error
	RerunFailed(ctx context.Context, runID int64) error
	DefaultBranch(ctx context.Context) (string, error)
	BranchRules(ctx context.Context, branch string) (*github.Rules, error)
	Review(ctx context.Context, number int, body string) error
	ReviewBodies(ctx context.Context, number int) ([]string, error)
	CreatePR(ctx context.Context, branch, base, title, body string) (*github.PR, error)
	EditBody(ctx context.Context, number int, body string) error
	Comment(ctx context.Context, number int, body string) error
	CommentBodies(ctx context.Context, number int) ([]string, error)
	FailedLog(ctx context.Context, runID int64, lines int) (string, error)
	Checks(ctx context.Context, ref string) (*github.Commit, error)
}

type beadStore interface {
	BlockOn(ctx context.Context, actor, id string, deps []string) error
	Blocks(ctx context.Context, id string) ([]beads.Bead, error)
	Children(ctx context.Context, id string) ([]beads.Bead, error)
	Claim(ctx context.Context, id, actor string) error
	CloseWithResult(ctx context.Context, id, actor, reason string) (*beads.Bead, error)
	Comment(ctx context.Context, id, actor, text string) error
	Comments(ctx context.Context, id string) ([]beads.Note, error)
	Deps(ctx context.Context, id string) ([]beads.Dep, error)
	File(ctx context.Context, actor string, spec beads.Spec) (string, error)
	Heartbeat(ctx context.Context, id, actor string) error
	KVGet(ctx context.Context, key string) (string, bool, error)
	KVSet(ctx context.Context, key, value string) error
	Lint(ctx context.Context, id string) string
	List(ctx context.Context, status, label string) ([]beads.Bead, error)
	ListByIDs(ctx context.Context, ids ...string) ([]beads.Bead, error)
	ListFull(ctx context.Context, status, label string) ([]beads.Bead, error)
	Ready(ctx context.Context, anyLabel []string) ([]beads.Bead, error)
	Show(ctx context.Context, id string) (*beads.Bead, error)
	Unblock(ctx context.Context, actor, id, dependsOn string) error
	Update(ctx context.Context, id, actor string, u beads.Update) error
}

// Repo is one registered repo.
type Repo struct {
	Name      string
	Path      string
	BD        beadStore
	GH        GitHub
	Git       *gitx.Repo
	Log       *events.Log
	PluginDir string
	// Mirror is the repo's bare mirror, the clone runs start from
	// (gitx.Repo.SyncMirror).
	Mirror string

	// cfg is the repo's config, swapped when the config file changes.
	cfg atomic.Pointer[config.Repo]
	// facts are what GitHub says of the default branch, read at start and
	// after a refused merge.
	facts atomic.Pointer[Facts]
	usage atomic.Pointer[boardUsage]

	// mainHead is main's head sha and when this process first saw it, read
	// by the tick and the lead's merge list (mainChecks). It is not kept
	// across restarts: after one, the age counts from the restart, so red
	// PRs wait at most pipeline.MainChecksAfter longer, the safe direction.
	mainMu   sync.Mutex
	mainHead pipeline.MainHead

	// Only the tick uses these logs. A rerun has a new job URL even
	// when GitHub reuses the workflow run ID.
	failedLogs map[string]string
	// Tick retries just the failed writes. Startup also covers a crash
	// between bd close and cleanup.
	pendingCleanup map[string]struct{}

	// onRecord, when set (tests), hears every record committed to a bead.
	onRecord func(id string, d runrec.Doc)
	// onAnswerWritten, when set (tests), runs once an answer has reopened
	// bead id, before its comment is written.
	onAnswerWritten func(id string)
}

// NewRepo is the repo at path, named after its directory, with its clients.
func NewRepo(path string, cfg *config.Repo) *Repo {
	name := filepath.Base(path)
	r := &Repo{Name: name, Path: path,
		BD: &beads.Client{Dir: path}, GH: &github.Client{Dir: path},
		Git: &gitx.Repo{Dir: path}, Log: events.Open(path, name)}
	r.SetConfig(cfg)
	return r
}

// Config is the repo's config as it is now.
func (r *Repo) Config() *config.Repo { return r.cfg.Load() }

// SetConfig replaces the repo's config.
func (r *Repo) SetConfig(c *config.Repo) { r.cfg.Store(c) }

// Facts are what GitHub says of a repo: its default branch and that
// branch's rules.
type Facts struct {
	Branch string
	Rules  github.Rules
}

// Branch is the repo's default branch, where PRs go and merge; "" until
// LoadRules has read it.
func (r *Repo) Branch() string {
	if f := r.facts.Load(); f != nil {
		return f.Branch
	}
	return ""
}

// RequiredChecks are the checks the default branch's rules require; none
// means every check on the PR.
func (r *Repo) RequiredChecks() []string {
	if f := r.facts.Load(); f != nil {
		return f.Rules.RequiredChecks
	}
	return nil
}

// SetFacts sets what GitHub says of the repo, for tests and LoadRules.
func (r *Repo) SetFacts(f Facts) { r.facts.Store(&f) }

// Tunables. They are constants of the design, not settings.
const (
	DefaultInterval = 45 * time.Second
	DefaultTimeout  = 45 * time.Minute
	StuckAfter      = 24 * time.Hour
	MaxReviewRounds = 6               // review rounds on one PR before the bead goes to the lead
	LimitProbe      = time.Hour       // retry after a usage limit with no reset time
	LimitCheck      = 5 * time.Minute // probe a provider at its usage limit for an early reset
	actorDispatcher = pipeline.ActorDispatcher
)

// Dispatcher runs the loop.
type Dispatcher struct {
	global       atomic.Pointer[config.Global]
	configFile   string
	configStamp  time.Time
	configFailed string // the last reload error, logged once
	Repos        []*Repo
	Backends     map[string]agent.Backend // by provider, the prefix of a pinned model id
	// Workspace is where unconfined runs (implement, review, refine) work.
	Workspace Workspace
	Notifier  notify.Notifier
	Out       io.Writer // human-readable progress; nil discards

	Interval time.Duration
	Timeout  time.Duration
	// reviewRounds is MaxReviewRounds, lowered by tests.
	reviewRounds int
	// factorySlug is the factory's own GitHub repo, where the retro files
	// (sourceSlug); tests set their own.
	factorySlug string
	Control     config.ControlFile // pause, cap and usage limits
	// Tracker finds the repo whose backlog takes the retro's beads; nil is
	// the gh CLI.
	Tracker Tracker
	// retroBeads, when set (tests), stands in for that repo's beads.
	retroBeads RetroBacklog

	mu       sync.Mutex
	runs     map[string]*liveRun
	tickNow  chan struct{}
	lastTick time.Time
	stopping bool                 // the dispatcher is draining bead results
	digestAt map[string]time.Time // last digest attempt per repo
	// unobservedLast is, by repo, the stage:merge beads that failed to
	// observe on its last tick (pipeline.MergeHeldNotice).
	unobservedLast map[string][]string
	// mainRed is, by repo, whether its default branch was red when last
	// read: what confirms a broken bead for P0 (pipeline.Level).
	mainRed map[string]bool
	// mainFailed is, by repo, the checks failed at its default branch's head
	// when last read (pipeline.MainFailed), for implement briefs.
	mainFailed map[string][]string
	// Planning rounds going (backlog refinement and replan), by repo, and
	// each repo's last refinement round.
	planning   map[string]*planningRun
	refineLast map[string]pipeline.LastRefine
	// Usage-limit probes, by scope: when each was last probed (or paused),
	// and the probes going.
	probedAt map[string]time.Time
	probes   map[string]context.CancelFunc
	probeWG  sync.WaitGroup
	retro    retroState
	// clock is read by background goroutines while tests replace it, so it
	// has no lock shared with mu; nil is time.Now.
	clock atomic.Pointer[func() time.Time]
}

// New fills in defaults.
func New(g *config.Global, repos []*Repo, backends map[string]agent.Backend, n notify.Notifier, out io.Writer) *Dispatcher {
	if n == nil {
		n = notify.Noop{}
	}
	if out == nil {
		out = io.Discard
	}
	d := &Dispatcher{Repos: repos, Backends: backends, Notifier: n, Out: out,
		Interval: DefaultInterval, Timeout: DefaultTimeout, Control: config.DefaultControl(), reviewRounds: MaxReviewRounds, factorySlug: sourceSlug(),
		runs: map[string]*liveRun{}, tickNow: make(chan struct{}, 1), digestAt: map[string]time.Time{},
		unobservedLast: map[string][]string{},
		mainRed:        map[string]bool{}, mainFailed: map[string][]string{},
		planning: map[string]*planningRun{}, refineLast: map[string]pipeline.LastRefine{},
		probedAt: map[string]time.Time{}, probes: map[string]context.CancelFunc{}}
	d.SetGlobal(g)
	d.SetNow(time.Now)
	return d
}

// Global is the factory config as it is now.
func (d *Dispatcher) Global() *config.Global { return d.global.Load() }

// SetGlobal replaces the factory config.
func (d *Dispatcher) SetGlobal(g *config.Global) { d.global.Store(g) }

// Now is the dispatcher's clock: time.Now unless SetNow replaced it.
func (d *Dispatcher) Now() time.Time {
	if now := d.clock.Load(); now != nil {
		return (*now)()
	}
	return time.Now()
}

// SetNow replaces the clock, safely while goroutines read it; nil restores
// time.Now.
func (d *Dispatcher) SetNow(now func() time.Time) {
	if now == nil {
		d.clock.Store(nil)
		return
	}
	d.clock.Store(&now)
}

func (d *Dispatcher) logf(format string, a ...any) {
	fmt.Fprintf(d.Out, "%s %s\n", d.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

// Lock takes the single-dispatcher lock. Two dispatchers would race claims and
// merges; the second one refuses to start.
func Lock() (*os.File, error) {
	f, err := lockFile(filepath.Join(config.Home(), "dispatcher.lock"))
	if errors.Is(err, filelock.ErrLocked) {
		return nil, fmt.Errorf("another dispatcher is running (%s)", filepath.Join(config.Home(), "dispatcher.lock"))
	}
	return f, err
}

// Running reports whether a dispatcher holds the lock.
func Running() bool { return filelock.Held(filepath.Join(config.Home(), "dispatcher.lock")) }

// lockFile takes an exclusive lock on path, held while the file stays open,
// and writes the pid in it. Another holder makes it fail with
// filelock.ErrLocked.
func lockFile(path string) (*os.File, error) {
	f, err := filelock.TryLock(path)
	if err != nil {
		return nil, err
	}
	_ = f.Truncate(0)
	fmt.Fprintf(f, "%d\n", os.Getpid())
	return f, nil
}

// Run ticks every interval, and as soon as a run's process ends, so its
// result is applied and the next run starts without waiting. When ctx ends it
// stops every live run and releases its bead.
func (d *Dispatcher) Run(ctx context.Context) error {
	if err := d.checkBackends(); err != nil {
		return err
	}
	if d.Workspace == nil {
		return errors.New("no workspace for runs")
	}
	if err := d.sweepWorkspaces(ctx); err != nil {
		return fmt.Errorf("cleaning up after stopped runs: %w", err)
	}
	if err := d.awaitFacts(ctx); err != nil {
		return nil // stopped while waiting
	}
	d.migrateLater(ctx)
	d.clearClosedLeftovers(ctx)
	replies := d.Notifier.Replies(ctx)
	t := time.NewTicker(d.Interval)
	defer t.Stop()
	d.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			d.Shutdown()
			return nil
		case rep, ok := <-replies:
			if !ok {
				replies = nil
				continue
			}
			d.HandleReply(ctx, rep)
		case <-t.C:
			d.Tick(ctx)
		case <-d.tickNow:
			if ctx.Err() == nil { // stopping: Shutdown applies what ended
				d.Tick(ctx)
			}
		}
	}
}

// wake requests a tick as soon as the current one ends. One pending tick
// covers all the work that becomes ready before then.
func (d *Dispatcher) wake() {
	select {
	case d.tickNow <- struct{}{}:
	default:
	}
}

// checkBackends refuses a configured model whose provider has no backend:
// every model of a list takes runs, so one the dispatcher cannot start would
// fail every run sent to it.
func (d *Dispatcher) checkBackends() error {
	return d.checkModels(d.Global().Models)
}

// checkModels refuses models naming a provider with no backend.
func (d *Dispatcher) checkModels(m config.Models) error {
	for key, list := range m.Roles() {
		for _, id := range list {
			if _, _, err := d.backend(id); err != nil {
				return fmt.Errorf("models.%s: %w", key, err)
			}
		}
	}
	return nil
}

// awaitFacts reads every repo's facts from GitHub before the first tick, and
// tries again each interval while GitHub cannot be reached: runs need the
// default branch. It fails only when ctx ends.
func (d *Dispatcher) awaitFacts(ctx context.Context) error {
	for {
		missing := 0
		for _, r := range d.Repos {
			if r.Branch() != "" {
				continue
			}
			if err := r.LoadRules(ctx); err != nil {
				missing++
				d.logf("%s: could not read the default branch and its rules from GitHub, trying again in %s: %v", r.Name, d.Interval, err)
			}
		}
		if missing == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.Interval):
		}
	}
}

func (d *Dispatcher) loadRules(ctx context.Context, r *Repo) {
	if err := r.LoadRules(ctx); err != nil {
		d.logf("%s: could not read branch rules, keeping the ones read before: %v", r.Name, err)
	}
}

// LoadRules reads the repo's default branch and its rules from GitHub. On an
// error the facts read before stay in force.
func (r *Repo) LoadRules(ctx context.Context) error {
	branch, err := r.GH.DefaultBranch(ctx)
	if err != nil {
		return err
	}
	rules, err := r.GH.BranchRules(ctx, branch)
	if err != nil {
		return err
	}
	r.SetFacts(Facts{Branch: branch, Rules: *rules})
	return nil
}

// policy builds the pipeline policy for a repo. Merge methods come from the
// branch rules GitHub gave, never a hardcoded method.
func (d *Dispatcher) policy(r *Repo) pipeline.Policy {
	p := r.policy(d.Global().AutoMerge)
	p.Backends = make(map[string]bool, len(d.Backends))
	for provider := range d.Backends {
		p.Backends[provider] = true
	}
	return p
}

func (r *Repo) policy(autoMerge bool) pipeline.Policy {
	p := pipeline.Policy{
		Models:        r.Config().Models,
		DefaultBranch: r.Branch(),
		AutoMerge:     autoMerge,
		StuckAfter:    StuckAfter,
	}
	if f := r.facts.Load(); f != nil {
		p.MergeQueue = f.Rules.MergeQueue
		p.MergeMethods = f.Rules.MergeMethods
	}
	return p
}

func (d *Dispatcher) loadControl() config.Control {
	c, err := d.Control.Load()
	if err != nil {
		d.logf("control state: new runs held: %v", err)
		return config.Control{Paused: true}
	}
	return *c
}

// Tick runs one pass. Every external call can fail (the laptop just woke,
// the network is down); a failed call skips that piece until the next tick
// and is never read as a transition.
func (d *Dispatcher) Tick(ctx context.Context) {
	// Runs that ended are applied first: a usage limit one hit must hold
	// in the control state the starts below read.
	d.superviseRuns(ctx)
	d.reload()
	ctrl := d.loadControl()
	d.probeLimits(ctx, &ctrl)
	d.resumeAfterLimit(ctx, &ctrl)
	for _, r := range d.Repos {
		if ctx.Err() != nil {
			return
		}
		d.tickRepo(ctx, r, &ctrl)
	}
	d.maybeDigest(ctx)
	if !ctrl.Paused {
		d.maybeRetro(ctx)
	}
}

// resumeAfterLimit clears each scope's usage limit once it has reset. The
// snapshot c only says whether to look: a run may have set a later limit
// since, so the limits to clear are chosen again from the state being
// updated.
func (d *Dispatcher) resumeAfterLimit(ctx context.Context, c *config.Control) {
	if len(pipeline.ExpiredLimits(c.Limits, d.Now())) == 0 {
		return
	}
	var reset []string
	if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) {
		reset = pipeline.ExpiredLimits(c.Limits, d.Now())
		for _, s := range reset {
			delete(c.Limits, s)
		}
	}); err != nil {
		d.logf("control state: %v", err)
		return
	}
	for _, s := range reset {
		delete(c.Limits, s)
		for _, r := range d.Repos {
			_ = r.Log.Add(events.Event{Event: events.FactoryResumed, Detail: s + " usage limit reset"})
		}
	}
}

// probeLimits starts a probe of each scope at its usage limit, at most
// every LimitCheck and one at a time per scope, that asks whether the limit
// still holds. Probes run in the background, so a slow provider does not
// hold up the tick. A probe that lifts a limit wakes the dispatcher.
func (d *Dispatcher) probeLimits(ctx context.Context, c *config.Control) {
	d.mu.Lock()
	probing := make(map[string]bool, len(d.probes))
	for s := range d.probes {
		probing[s] = true
	}
	due := pipeline.ProbesDue(c.Limits, d.probedAt, probing, d.Now(), LimitCheck)
	d.mu.Unlock()
	for _, s := range due {
		if ctx.Err() != nil {
			return
		}
		model := d.probeModel(s, c.Limits[s])
		d.mu.Lock()
		d.probedAt[s] = d.Now()
		if model == "" {
			d.mu.Unlock()
			continue
		}
		if d.probes == nil {
			d.probes = map[string]context.CancelFunc{}
		}
		pctx, cancel := context.WithCancel(ctx)
		d.probes[s] = cancel
		until := c.Limits[s].Until
		d.probeWG.Go(func() { d.probeLimit(pctx, s, model, until) })
		d.mu.Unlock()
	}
}

// probeLimit probes scope with model and lifts its limit when it no longer
// holds: a limit can end before its reset time. A failed or stopped probe
// changes nothing. The limit is lifted only if it still ends at probed, as
// when the probe started, so a later limit a run set meanwhile stands. A
// run that confirms the same reset time leaves no such trace, so
// pauseForLimit stops the probe instead; ctx is read under the control
// file's lock because that stop comes just before pauseForLimit's own
// update.
func (d *Dispatcher) probeLimit(ctx context.Context, scope, model string, probed time.Time) {
	defer func() {
		d.mu.Lock()
		d.probes[scope]()
		delete(d.probes, scope)
		d.mu.Unlock()
	}()
	b, id, err := d.backend(model)
	if err != nil {
		d.logf("limit probe %s: %v", scope, err)
		return
	}
	provider, _ := agentrun.Split(model)
	spec := agent.Spec{Model: id}
	remove := func() {}
	var meter agentrun.Result
	var probe events.Event
	if agent.ProbeContained(provider) {
		if remove, err = d.probeSpec(ctx, scope, provider, &spec); err != nil {
			d.logf("limit probe %s: %v", scope, err)
			return
		}
	} else if len(d.Repos) > 0 {
		// Global probes belong to one journal only, regardless of repo count.
		spec.Meter = &meter
		probe = d.beginHelper(d.Repos[0], model, events.ProbeStarted)
	}
	err = b.Probe(ctx, spec)
	if spec.Meter != nil {
		d.endHelper(d.Repos[0], probe, events.ProbeEnded, meter, err)
	}
	remove()
	if err != nil {
		if _, limited := errors.AsType[*agentrun.LimitError](err); !limited {
			d.logf("limit probe %s: %v", scope, err)
		}
		return
	}
	lifted := false
	if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) {
		if ctx.Err() == nil && c.Limits[scope].Until.Equal(probed) {
			delete(c.Limits, scope)
			lifted = true
		}
	}); err != nil {
		d.logf("control state: %v", err)
		return
	}
	if !lifted {
		return
	}
	for _, r := range d.Repos {
		_ = r.Log.Add(events.Event{Event: events.FactoryResumed, Detail: scope + " usage limit lifted early"})
	}
	d.wake()
}

// stopProbes stops the usage-limit probes going and waits for them to end.
func (d *Dispatcher) stopProbes() {
	d.mu.Lock()
	for _, cancel := range d.probes {
		cancel()
	}
	d.mu.Unlock()
	d.probeWG.Wait()
}

// probeModel is the model to probe the limit l on scope with: the one that
// hit it, else (a limit recorded without one) the first configured model it
// covers.
func (d *Dispatcher) probeModel(scope string, l config.Limit) string {
	if l.Model != "" {
		return l.Model
	}
	for _, r := range d.Repos {
		for _, list := range r.Config().Models.Roles() {
			for _, id := range list {
				if pipeline.Covers(scope, l, id) {
					return id
				}
			}
		}
	}
	return ""
}

// pickModel picks the model a run of a role other than build or review
// starts on from list, as builds pick theirs but over that role's own starts
// (with none, the first model not at a limit), and reports
// whether every model of list is at a usage limit.
func (d *Dispatcher) pickModel(c *config.Control, list []string, starts map[string]time.Time) (model string, limited bool) {
	paused := pipeline.InForce(c.Limits, d.Now())
	model, ok := pipeline.PickModel(list, paused, pipeline.ModelHistory{LastStart: starts})
	return model, len(list) > 0 && !ok
}

// backend is the backend of model, a pinned id, and the provider's own id
// for it.
func (d *Dispatcher) backend(model string) (agent.Backend, string, error) {
	provider, id := agentrun.Split(model)
	b, err := d.providerBackend(provider)
	if err != nil {
		return nil, "", fmt.Errorf("model %q: %w", model, err)
	}
	if id == "" {
		return nil, "", fmt.Errorf("model %q: no model id", model)
	}
	return b, id, nil
}

// providerBackend is the backend of provider.
func (d *Dispatcher) providerBackend(provider string) (agent.Backend, error) {
	b, ok := d.Backends[provider]
	if !ok {
		return nil, fmt.Errorf("no agent backend for provider %q", provider)
	}
	return b, nil
}

func (d *Dispatcher) beginHelper(r *Repo, model, event string) events.Event {
	now := d.Now()
	e := events.Event{Event: event, Time: now, Run: newID("helper-", now), Model: model}
	if err := r.Log.Add(e); err != nil {
		d.logf("%s: record %s: %v", r.Name, event, err)
	}
	return e
}

func (d *Dispatcher) endHelper(r *Repo, e events.Event, end string, res agentrun.Result, err error) {
	e.Event, e.Time = end, d.Now()
	if err != nil {
		e.Detail = "failed"
	}
	e.Measure(e.Model, res)
	if err := r.Log.Add(e); err != nil {
		d.logf("%s: record %s: %v", r.Name, end, err)
	}
}

func (d *Dispatcher) ask(ctx context.Context, r *Repo, model, start, end string, q agent.Query) (string, error) {
	be, id, err := d.backend(model)
	if err != nil {
		return "", err
	}
	e := d.beginHelper(r, model, start)
	var meter agentrun.Result
	q.Model, q.Effort, q.Meter = id, agentrun.Effort(model), &meter
	answer, err := be.Ask(ctx, q)
	d.endHelper(r, e, end, meter, err)
	return answer, err
}

// start starts spec on the backend of model, a pinned id.
func (d *Dispatcher) start(ctx context.Context, model string, spec agent.Spec) (agent.Run, error) {
	b, id, err := d.backend(model)
	if err != nil {
		return nil, err
	}
	spec.Model, spec.Effort = id, agentrun.Effort(model)
	return b.Start(ctx, spec)
}

func (d *Dispatcher) send(ctx context.Context, m notify.Message) {
	if err := d.Notifier.Send(ctx, m); err != nil {
		d.logf("notify: %v", err)
	}
}

// noticeOnce logs ev once and sends n only the first time.
func (d *Dispatcher) noticeOnce(ctx context.Context, r *Repo, ev events.Event, n notify.Notice) bool {
	added, err := r.Log.Once(ev)
	if err != nil {
		d.logf("%s %s: record %s: %v", r.Name, ev.Bead, ev.Event, err)
		return false
	}
	if added {
		d.send(ctx, n.Message())
	}
	return true
}

func newID(prefix string, now time.Time) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return prefix + now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b)
}
