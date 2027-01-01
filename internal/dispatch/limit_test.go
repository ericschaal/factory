package dispatch

import (
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// A limit a run extended in the control file after the tick's snapshot
// survives resumeAfterLimit; a limit that has reset in the file is cleared.
func TestResumeAfterLimitKeepsLimitExtendedSinceSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	repo := t.TempDir()
	d := &Dispatcher{Control: config.ControlFile(filepath.Join(t.TempDir(), "state.json")), Out: io.Discard,
		Repos: []*Repo{{Name: "r", Path: repo, Log: events.Open(repo, "r")}}}
	d.SetNow(func() time.Time { return now })

	snapshot := &config.Control{Limits: map[string]config.Limit{
		"claude": {Until: now.Add(-time.Minute)}, "other": {Until: now.Add(-time.Minute)}}}
	// After the snapshot, a run hit claude's limit again.
	if _, err := d.Control.Update(func(c *config.Control) {
		c.Limits = map[string]config.Limit{"claude": {Until: now.Add(time.Hour)}, "other": {Until: now.Add(-time.Minute)}}
	}); err != nil {
		t.Fatal(err)
	}

	d.resumeAfterLimit(t.Context(), snapshot)

	c, err := d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.Limits["claude"].Until.Equal(now.Add(time.Hour)) || !c.Limits["other"].Until.IsZero() {
		t.Errorf("control limits %v, want claude's new limit only", c.Limits)
	}
	if _, ok := snapshot.Limits["claude"]; !ok {
		t.Errorf("claude removed from the snapshot")
	}
	if _, ok := snapshot.Limits["other"]; ok {
		t.Errorf("other still in the snapshot")
	}
	evs, err := events.Read(events.Path(repo))
	if err != nil {
		t.Fatal(err)
	}
	var resumed []string
	for _, e := range evs {
		if e.Event == events.FactoryResumed {
			resumed = append(resumed, e.Detail)
		}
	}
	if len(resumed) != 1 || resumed[0] != "other usage limit reset" {
		t.Errorf("resumed events %v, want only other's reset", resumed)
	}
}

func TestRecoveryKeepsReportedLimit(t *testing.T) {
	t.Parallel()
	b := beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: "factory-test", Labels: []string{beads.StageImplement}}
	r := NewRepo(t.TempDir(), nil)
	r.BD = completionStore{bead: &b}
	d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": &agent.Claude{}}, nil, nil)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "control.json"))
	d.SetNow(func() time.Time { return time.Unix(1796314190, 0) })
	writeFile(t, jobPath(r, b.Assignee), `{"model":"claude:opus","implement":{}}`)
	writeFile(t, logPath(r, b.Assignee), `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796314200}}
{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"limited"}`)
	if !d.recover(t.Context(), r, []beads.Bead{b}) {
		t.Fatal("did not recover the run")
	}
	state, err := d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := state.Limits["claude"]; got.Model != "claude:opus" || got.Until.Unix() != 1796314200 {
		t.Errorf("recovered limit = %+v", got)
	}
}

// A live session's limit is kept as a run's is: on its provider, until its
// reset time, never over a later one, and only while it holds.
func TestRecordSessionLimit(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	hit := now.Add(-10 * time.Minute)
	later := config.Limit{Until: now.Add(5 * time.Hour), Model: "codex:other"}
	for name, c := range map[string]struct {
		err    error
		before map[string]config.Limit
		want   map[string]config.Limit
		logged int
	}{
		"no limit":         {},
		"in force":         {err: &agentrun.LimitError{At: hit, Reset: now.Add(time.Hour)}, want: map[string]config.Limit{"codex": {Until: now.Add(time.Hour), Model: "codex:m"}}, logged: 1},
		"no reset time":    {err: &agentrun.LimitError{At: hit}, want: map[string]config.Limit{"codex": {Until: hit.Add(time.Hour), Model: "codex:m"}}, logged: 1},
		"over":             {err: &agentrun.LimitError{At: hit, Reset: now.Add(-time.Minute)}},
		"over, no reset":   {err: &agentrun.LimitError{At: now.Add(-2 * time.Hour)}},
		"a later one held": {err: &agentrun.LimitError{At: hit, Reset: now.Add(time.Hour)}, before: map[string]config.Limit{"codex": later}, want: map[string]config.Limit{"codex": later}, logged: 1},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			control := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			if _, err := control.Update(func(ctl *config.Control) { *ctl = config.Control{Limits: c.before} }); err != nil {
				t.Fatal(err)
			}
			r := &Repo{Name: "r", Path: dir, Log: events.Open(dir, "r")}
			if err := RecordSessionLimit(control, r, "codex:m", agentrun.Result{Err: c.err}, now); err != nil {
				t.Fatal(err)
			}
			got, err := control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if !maps.EqualFunc(got.Limits, c.want, func(a, b config.Limit) bool { return a.Until.Equal(b.Until) && a.Model == b.Model }) {
				t.Errorf("limits %+v, want %+v", got.Limits, c.want)
			}
			// What the dispatcher's runs, and the next factory plan, go by.
			if scope := pipeline.PausedBy(pipeline.InForce(got.Limits, now), "codex:any"); (scope != "") != (len(c.want) > 0) {
				t.Errorf("a codex run is stopped by %q", scope)
			}
			evs, err := r.Log.Read()
			if err != nil || len(evs) != c.logged || (c.logged > 0 && evs[0].Event != events.FactoryPaused) {
				t.Errorf("journal %+v, %v; want %d pauses", evs, err, c.logged)
			}
		})
	}
}

// probeLimits lifts a limit early only when a probe says it no longer holds,
// probes at most every LimitCheck, and leaves a limit set since the probe.
func TestProbeLimits(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	type probeFunc = func(context.Context, string) error
	for _, c := range []struct {
		name      string
		probe     func(d *Dispatcher) probeFunc // nil: the probe fails
		probedAgo time.Duration
		wantProbe bool
		wantUntil time.Time // zero: lifted
	}{
		{"reset early", func(*Dispatcher) probeFunc {
			return func(context.Context, string) error { return nil }
		}, LimitCheck, true, time.Time{}},
		{"still limited", func(*Dispatcher) probeFunc {
			return func(context.Context, string) error {
				return &agentrun.LimitError{}
			}
		}, LimitCheck, true, until},
		{"probe failed", nil, LimitCheck, true, until},
		{"probed recently", func(*Dispatcher) probeFunc {
			return func(context.Context, string) error { return nil }
		}, time.Minute, false, until},
		{"limit set during the probe", func(d *Dispatcher) probeFunc {
			return func(context.Context, string) error {
				d.pauseForLimit("claude:claude-opus-5-5", &agentrun.LimitError{Reset: until.Add(time.Hour)})
				return nil
			}
		}, LimitCheck, true, until.Add(time.Hour)},
		// The probe's "no limit" predates the run's limit with the same
		// reset time, which leaves Until as the probe found it.
		{"limit confirmed during the probe", func(d *Dispatcher) probeFunc {
			return func(context.Context, string) error {
				d.pauseForLimit("claude:claude-opus-5-5", &agentrun.LimitError{Reset: until})
				return nil
			}
		}, LimitCheck, true, until},
		// factory plan is another process: it leaves no trace but the state.
		{"limit confirmed by a live session during the probe", func(d *Dispatcher) probeFunc {
			return func(context.Context, string) error {
				res := agentrun.Result{Err: &agentrun.LimitError{At: now, Reset: until}}
				return RecordSessionLimit(d.Control, d.Repos[0], "claude:claude-opus-5-5", res, now)
			}
		}, LimitCheck, true, until},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := t.TempDir()
			fb := &fakeBackend{}
			ws := newFakeWorkspace(t.TempDir())
			d := &Dispatcher{Control: config.ControlFile(filepath.Join(t.TempDir(), "state.json")), Out: io.Discard,
				Repos:    []*Repo{{Name: "r", Path: repo, Log: events.Open(repo, "r")}},
				Backends: map[string]agent.Backend{"claude": fb}, Workspace: ws, tickNow: make(chan struct{}, 1),
				probedAt: map[string]time.Time{"claude": now.Add(-c.probedAgo)}}
			d.SetNow(func() time.Time { return now })
			if c.probe != nil {
				fb.probe = c.probe(d)
			}
			snapshot, err := d.Control.Update(func(c *config.Control) {
				c.Limits = map[string]config.Limit{"claude": {Until: until, Model: "claude:claude-opus-5-5"}}
			})
			if err != nil {
				t.Fatal(err)
			}

			d.probeLimits(context.Background(), snapshot)
			d.probeWG.Wait()

			evs, err := d.Repos[0].Log.Read()
			if err != nil {
				t.Fatal(err)
			}
			if runs := pipeline.UsageRuns(evs); (len(runs) == 1 && runs[0].Stage == "probe") != c.wantProbe {
				t.Fatalf("probe runs %+v, want probe %v", runs, c.wantProbe)
			}
			if probed := len(fb.probes) == 1 && fb.probes[0] == "claude-opus-5-5"; probed != c.wantProbe {
				t.Errorf("probes %v, want a probe of claude-opus-5-5: %v", fb.probes, c.wantProbe)
			}
			got, err := d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if !got.Limits["claude"].Until.Equal(c.wantUntil) {
				t.Errorf("claude limit until %v, want %v", got.Limits["claude"].Until, c.wantUntil)
			}
			if (len(d.tickNow) == 1) != c.wantUntil.IsZero() {
				t.Error("only lifting a pause should wake the dispatcher")
			}
			// The tick goes on with its snapshot; the next tick reads the lift.
			if !snapshot.Limits["claude"].Until.Equal(until) {
				t.Errorf("the tick's snapshot changed to %v", snapshot.Limits)
			}
			if lifted, want := resumed(t, repo), c.wantUntil.IsZero(); (len(lifted) == 1 && lifted[0] == "claude usage limit lifted early") != want || len(lifted) > 1 {
				t.Errorf("resumed events %v, want claude's early lift: %v", lifted, want)
			}
			if len(d.probes) != 0 {
				t.Errorf("probes still marked as going: %v", d.probes)
			}
			// claude's probe asks on the host.
			if left, _ := ws.List(context.Background(), ""); len(left) != 0 {
				t.Errorf("workspaces made for claude's probe: %v", left)
			}
		})
	}
}

// resumed lists the details of the FactoryResumed events in repo's log.
func resumed(t *testing.T, repo string) []string {
	t.Helper()
	evs, err := events.Read(events.Path(repo))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Event == events.FactoryResumed {
			out = append(out, e.Detail)
		}
	}
	return out
}

// A probe that hangs holds up neither the tick nor the next one, and no
// second probe of that provider starts while it runs. When it ends saying
// the limit is gone, the limit is lifted.
func TestTickGoesOnWhileProbeHangs(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	started, release := make(chan struct{}, 2), make(chan struct{})
	fb := &fakeBackend{probe: func(ctx context.Context, _ string) error {
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	repo := t.TempDir()
	out := &lockedBuffer{}
	// bd is missing, so tickRepo logs that it skips the repo: proof it ran.
	bd := &beads.Client{Dir: repo, Bin: filepath.Join(t.TempDir(), "no-bd")}
	d := &Dispatcher{Control: config.ControlFile(filepath.Join(t.TempDir(), "state.json")),
		Out:      out,
		Repos:    []*Repo{{Name: "r", Path: repo, BD: bd, Log: events.Open(repo, "r")}},
		Backends: map[string]agent.Backend{"claude": fb}, Workspace: newFakeWorkspace(t.TempDir()),
		probedAt: map[string]time.Time{}}
	d.SetGlobal(&config.Global{})
	clock := newFakeClock(now)
	d.SetNow(clock.Now)
	t.Cleanup(d.stopProbes)
	if _, err := d.Control.Update(func(c *config.Control) {
		c.Limits = map[string]config.Limit{
			"claude": {Until: now.Add(time.Hour), Model: "claude:claude-opus-5-5"}, "other": {Until: now.Add(-time.Minute)}}
	}); err != nil {
		t.Fatal(err)
	}

	ticked := make(chan struct{})
	go func() { d.Tick(context.Background()); close(ticked) }()
	for _, ch := range []chan struct{}{ticked, started} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("the tick waited for the probe, or no probe started")
		}
	}

	// The rest of the tick ran: resumeAfterLimit cleared other's reset
	// limit, superviseRuns stamped the tick and tickRepo tried bd.
	c, err := d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Limits["other"]; ok || c.Limits["claude"].Until.IsZero() {
		t.Errorf("limits %v during the probe, want claude's only", c.Limits)
	}
	if !d.lastTick.Equal(now) {
		t.Errorf("superviseRuns did not run: last tick %v", d.lastTick)
	}
	if !strings.Contains(out.String(), "r: bd unavailable") {
		t.Errorf("tickRepo did not run; output:\n%s", out)
	}

	// The next tick, when a probe would be due again, starts none.
	now = clock.Add(LimitCheck)
	d.Tick(context.Background())
	if !d.lastTick.Equal(now) {
		t.Errorf("second tick did not run: last tick %v", d.lastTick)
	}
	fb.mu.Lock()
	probes := len(fb.probes)
	fb.mu.Unlock()
	if probes != 1 {
		t.Errorf("%d probes started, want 1", probes)
	}

	close(release)
	d.probeWG.Wait()
	if c, err = d.Control.Load(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Limits["claude"]; ok {
		t.Errorf("limits %v after the probe, want claude's lifted", c.Limits)
	}
	if got := resumed(t, repo); !slices.Contains(got, "claude usage limit lifted early") {
		t.Errorf("resumed events %v, want claude's early lift", got)
	}
}

// Shutdown stops a probe going and waits for it: a probe stopped this way
// lifts nothing, even when it returns no limit.
func TestShutdownStopsProbes(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	started := make(chan struct{})
	ended := false
	fb := &fakeBackend{probe: func(ctx context.Context, _ string) error {
		close(started)
		<-ctx.Done()
		time.Sleep(10 * time.Millisecond) // a slow exit: Shutdown waits for it
		ended = true
		return nil
	}}
	d := New(&config.Global{}, nil, map[string]agent.Backend{"claude": fb}, nil, nil)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	snapshot, err := d.Control.Update(func(c *config.Control) {
		c.Limits = map[string]config.Limit{"claude": {Until: until, Model: "claude:claude-opus-5-5"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	d.SetNow(func() time.Time { return now })

	d.probeLimits(context.Background(), snapshot)
	<-started
	d.Shutdown()

	if !ended {
		t.Errorf("Shutdown returned before the probe ended")
	}
	c, err := d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.Limits["claude"].Until.Equal(until) {
		t.Errorf("claude limit until %v after Shutdown, want %v", c.Limits["claude"].Until, until)
	}
}

// Resuming by hand lifts the usage limits too: the lead resumes after
// resetting a limit with the provider.
func TestResumeLiftsLimits(t *testing.T) {
	repo := t.TempDir()
	ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	if _, err := ctrl.Update(func(c *config.Control) {
		c.Paused = true
		c.Limits = map[string]config.Limit{"claude": {Until: time.Now().Add(time.Hour)}}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Pause(ctrl, []*Repo{{Name: "r", Path: repo, Log: events.Open(repo, "r")}}, false); err != nil {
		t.Fatal(err)
	}
	c, err := ctrl.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Paused || len(c.Limits) != 0 {
		t.Errorf("after resume: paused %v, limits %v", c.Paused, c.Limits)
	}
}

// After a restart the probe uses the model that hit the limit, kept in the
// control file, not the first configured model, which may be in another
// quota; a limit recorded without its model probes the first configured
// model it covers.
func TestProbeAfterRestart(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	cfg := defaultRepo()
	cfg.Models.Implement = config.ModelList{"agy:gemini-4-neon-low", "agy:claude-opus-5-5-high"}
	opus := &agentrun.LimitError{Quotas: []agentrun.Quota{{Name: "Claude and GPT models", Models: []string{"claude-opus-5-5"}}}, Reset: now.Add(time.Hour)}
	for _, c := range []struct {
		name      string
		set       func(d *Dispatcher)
		wantProbe string
	}{
		{"the model that hit it", func(d *Dispatcher) { d.pauseForLimit("agy:claude-opus-5-5-high", opus) }, "claude-opus-5-5-high"},
		{"recorded without one", func(d *Dispatcher) {
			if _, err := d.Control.Update(func(c *config.Control) { c.Limits = map[string]config.Limit{"agy": {Until: now.Add(time.Hour)}} }); err != nil {
				t.Fatal(err)
			}
		}, "gemini-4-neon-low"},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := t.TempDir()
			ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			ws := newFakeWorkspace(t.TempDir())
			dispatcher := func(fb *fakeBackend) *Dispatcher {
				d := &Dispatcher{Control: ctrl, Out: io.Discard,
					Repos:    []*Repo{testRepo(&Repo{Name: "r", Path: repo, Log: events.Open(repo, "r")}, cfg)},
					Backends: map[string]agent.Backend{"agy": fb}, Workspace: ws, probedAt: map[string]time.Time{}}
				d.SetNow(func() time.Time { return now })
				return d
			}
			c.set(dispatcher(&fakeBackend{}))

			fb := &fakeBackend{}
			d := dispatcher(fb) // restarted: nothing in memory
			snapshot, err := d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			d.probeLimits(context.Background(), snapshot)
			d.probeWG.Wait()
			if len(fb.probes) != 1 || fb.probes[0] != c.wantProbe {
				t.Errorf("probes %v, want one of %s", fb.probes, c.wantProbe)
			}
			// agy's probe asks in a workspace of its own, removed once it ends.
			if len(fb.probeDirs) != 1 || fb.probeDirs[0] == "" {
				t.Errorf("probe workspaces %q, want one", fb.probeDirs)
			}
			if left, _ := ws.List(context.Background(), ""); len(left) != 0 {
				t.Errorf("workspaces left after the probe: %v", left)
			}
		})
	}
}

// unwritableLog makes every write to r's journal fail, and returns the line
// that warns of a lost event of that kind.
func unwritableLog(t *testing.T, r *Repo) (warning func(event string) string) {
	t.Helper()
	path := events.Path(r.Path)
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return func(event string) string {
		return r.Name + ": record " + event + ": open " + path + ": " + syscall.EISDIR.Error() + "\n"
	}
}

// A limit change that one repo's journal cannot take warns of it, once per
// scope, and still takes effect and reaches the next repo's journal.
func TestLimitEventWriteFailures(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	const model = "agy:claude-opus-5-5-high"
	held := map[string]config.Limit{"agy:one": {Until: until, Model: model}}
	expired := map[string]config.Limit{"agy:one": {Until: now.Add(-time.Minute)}, "agy:two": {Until: now.Add(-time.Minute)}}
	for _, c := range []struct {
		name       string
		before     map[string]config.Limit
		act        func(d *Dispatcher, snapshot *config.Control)
		event      string
		details    []string
		wantLimits []string
		wantWake   bool
	}{
		{
			name: "pause",
			act: func(d *Dispatcher, _ *config.Control) {
				d.pauseForLimit(model, &agentrun.LimitError{Reset: until, Quotas: []agentrun.Quota{
					{Name: "one", Models: []string{"claude-opus-5-5"}}, {Name: "two", Models: []string{"claude-opus-5-5"}}}})
			},
			event:      events.FactoryPaused,
			details:    []string{"agy:one usage limit until " + until.Local().Format("15:04"), "agy:two usage limit until " + until.Local().Format("15:04")},
			wantLimits: []string{"agy:one", "agy:two"},
		},
		{
			name:    "scheduled reset",
			before:  expired,
			act:     func(d *Dispatcher, snapshot *config.Control) { d.resumeAfterLimit(t.Context(), snapshot) },
			event:   events.FactoryResumed,
			details: []string{"agy:one usage limit reset", "agy:two usage limit reset"},
		},
		{
			name:   "early reset",
			before: held,
			act: func(d *Dispatcher, snapshot *config.Control) {
				d.probeLimits(t.Context(), snapshot)
				d.probeWG.Wait()
			},
			event:    events.FactoryResumed,
			details:  []string{"agy:one usage limit lifted early"},
			wantWake: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad, good := NewRepo(filepath.Join(t.TempDir(), "bad"), nil), NewRepo(filepath.Join(t.TempDir(), "good"), nil)
			warning := unwritableLog(t, bad)
			out := &lockedBuffer{}
			fb := &fakeBackend{probe: func(context.Context, string) error { return nil }}
			d := New(&config.Global{}, []*Repo{bad, good}, map[string]agent.Backend{"agy": fb}, nil, out)
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			d.Workspace = newFakeWorkspace(t.TempDir())
			d.SetNow(func() time.Time { return now })
			snapshot, err := d.Control.Update(func(ctl *config.Control) { ctl.Limits = maps.Clone(c.before) })
			if err != nil {
				t.Fatal(err)
			}

			c.act(d, snapshot)

			if got, want := strings.Count(out.String(), warning(c.event)), len(c.details); got != want {
				t.Errorf("%d warnings %q, want %d; output:\n%s", got, warning(c.event), want, out)
			}
			ctl, err := d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(ctl.Limits)); !slices.Equal(got, c.wantLimits) {
				t.Errorf("limits on %v, want %v", got, c.wantLimits)
			}
			if got := len(d.tickNow) == 1; got != c.wantWake {
				t.Errorf("dispatcher woken: %v, want %v", got, c.wantWake)
			}
			evs, err := good.Log.Read()
			if err != nil {
				t.Fatal(err)
			}
			var details []string
			for _, e := range evs {
				if e.Event == c.event {
					details = append(details, e.Detail)
				}
			}
			if !slices.Equal(details, c.details) {
				t.Errorf("writable journal's %s events %q, want %q", c.event, details, c.details)
			}
		})
	}
}

// Not parallel: it captures os.Stderr.
func TestRecordSessionLimitEventWriteFailure(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
	warning := unwritableLog(t, r)
	control := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	printed := captureStderr(t)

	res := agentrun.Result{Err: &agentrun.LimitError{At: now, Reset: until}}
	if err := RecordSessionLimit(control, r, "codex:m", res, now); err != nil {
		t.Errorf("RecordSessionLimit = %v, want no error", err)
	}

	if got, want := printed(), warning(events.FactoryPaused); got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
	c, err := control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.Limits["codex"].Until.Equal(until) {
		t.Errorf("limits %v, want codex's until %v", c.Limits, until)
	}
}
