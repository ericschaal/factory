package dispatch

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
)

// A limit a run extended in the control file after the tick's snapshot
// survives resumeAfterLimit; a limit that has reset in the file is cleared.
func TestResumeAfterLimitKeepsLimitExtendedSinceSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	repo := t.TempDir()
	d := &Dispatcher{Control: config.ControlFile(filepath.Join(t.TempDir(), "state.json")), Now: func() time.Time { return now }, Out: io.Discard,
		Repos: []*Repo{{Name: "r", Path: repo, Log: events.Open(repo, "r")}}}

	snapshot := &config.Control{Cap: 1, LimitUntil: map[string]time.Time{
		"claude": now.Add(-time.Minute), "other": now.Add(-time.Minute)}}
	// After the snapshot, a run hit claude's limit again.
	if _, err := d.Control.Update(func(c *config.Control) {
		c.LimitUntil = map[string]time.Time{"claude": now.Add(time.Hour), "other": now.Add(-time.Minute)}
	}); err != nil {
		t.Fatal(err)
	}

	d.resumeAfterLimit(context.Background(), snapshot)

	c, err := d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.LimitUntil["claude"].Equal(now.Add(time.Hour)) || !c.LimitUntil["other"].IsZero() {
		t.Errorf("control limits %v, want claude's new limit only", c.LimitUntil)
	}
	if _, ok := snapshot.LimitUntil["claude"]; !ok {
		t.Errorf("claude removed from the snapshot")
	}
	if _, ok := snapshot.LimitUntil["other"]; ok {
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

// probeLimits lifts a limit early only when a probe says it no longer holds,
// probes at most every LimitCheck, and leaves a limit set since the probe.
func TestProbeLimits(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	type probeFunc = func(context.Context, string) (agent.Result, error)
	for _, c := range []struct {
		name      string
		probe     func(d *Dispatcher) probeFunc // nil: the probe fails
		probedAgo time.Duration
		wantProbe bool
		wantUntil time.Time // zero: lifted
	}{
		{"reset early", func(*Dispatcher) probeFunc {
			return func(context.Context, string) (agent.Result, error) { return agent.Result{}, nil }
		}, LimitCheck, true, time.Time{}},
		{"still limited", func(*Dispatcher) probeFunc {
			return func(context.Context, string) (agent.Result, error) {
				return agent.Result{Err: &agent.LimitError{}}, nil
			}
		}, LimitCheck, true, until},
		{"probe failed", nil, LimitCheck, true, until},
		{"probed recently", func(*Dispatcher) probeFunc {
			return func(context.Context, string) (agent.Result, error) { return agent.Result{}, nil }
		}, time.Minute, false, until},
		{"limit set during the probe", func(d *Dispatcher) probeFunc {
			return func(context.Context, string) (agent.Result, error) {
				d.pauseForLimit(context.Background(), "claude:claude-opus-5-5", &agent.LimitError{Reset: until.Add(time.Hour)})
				return agent.Result{}, nil
			}
		}, LimitCheck, true, until.Add(time.Hour)},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := t.TempDir()
			fb := &fakeBackend{}
			d := &Dispatcher{Control: config.ControlFile(filepath.Join(t.TempDir(), "state.json")), Now: func() time.Time { return now }, Out: io.Discard,
				Repos:      []*Repo{{Name: "r", Path: repo, Log: events.Open(repo, "r")}},
				Backends:   map[string]agent.Backend{"claude": fb},
				limitModel: map[string]string{"claude": "claude:claude-opus-5-5"},
				probedAt:   map[string]time.Time{"claude": now.Add(-c.probedAgo)}}
			if c.probe != nil {
				fb.probe = c.probe(d)
			}
			snapshot, err := d.Control.Update(func(c *config.Control) { c.LimitUntil = map[string]time.Time{"claude": until} })
			if err != nil {
				t.Fatal(err)
			}

			d.probeLimits(context.Background(), snapshot)
			d.probeWG.Wait()

			if probed := len(fb.probes) == 1 && fb.probes[0] == "claude-opus-5-5"; probed != c.wantProbe {
				t.Errorf("probes %v, want a probe of claude-opus-5-5: %v", fb.probes, c.wantProbe)
			}
			got, err := d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if !got.LimitUntil["claude"].Equal(c.wantUntil) {
				t.Errorf("claude limit until %v, want %v", got.LimitUntil["claude"], c.wantUntil)
			}
			// The tick goes on with its snapshot; the next tick reads the lift.
			if !snapshot.LimitUntil["claude"].Equal(until) {
				t.Errorf("the tick's snapshot changed to %v", snapshot.LimitUntil)
			}
			if lifted, want := resumed(t, repo), c.wantUntil.IsZero(); (len(lifted) == 1 && lifted[0] == "claude usage limit lifted early") != want || len(lifted) > 1 {
				t.Errorf("resumed events %v, want claude's early lift: %v", lifted, want)
			}
			if len(d.probes) != 0 {
				t.Errorf("probes still marked as going: %v", d.probes)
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
	fb := &fakeBackend{probe: func(ctx context.Context, _ string) (agent.Result, error) {
		started <- struct{}{}
		select {
		case <-release:
			return agent.Result{}, nil
		case <-ctx.Done():
			return agent.Result{}, ctx.Err()
		}
	}}
	repo := t.TempDir()
	out := &lockedBuffer{}
	// bd is missing, so tickRepo logs that it skips the repo: proof it ran.
	bd := &beads.Client{Dir: repo, Bin: filepath.Join(t.TempDir(), "no-bd")}
	d := &Dispatcher{Global: &config.Global{}, Control: config.ControlFile(filepath.Join(t.TempDir(), "state.json")),
		Now: func() time.Time { return now }, Out: out,
		Repos:      []*Repo{{Name: "r", Path: repo, BD: bd, Log: events.Open(repo, "r")}},
		Backends:   map[string]agent.Backend{"claude": fb},
		limitModel: map[string]string{"claude": "claude:claude-opus-5-5"},
		probedAt:   map[string]time.Time{}}
	t.Cleanup(d.stopProbes)
	if _, err := d.Control.Update(func(c *config.Control) {
		c.LimitUntil = map[string]time.Time{"claude": now.Add(time.Hour), "other": now.Add(-time.Minute)}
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
	if _, ok := c.LimitUntil["other"]; ok || c.LimitUntil["claude"].IsZero() {
		t.Errorf("limits %v during the probe, want claude's only", c.LimitUntil)
	}
	if !d.lastTick.Equal(now) {
		t.Errorf("superviseRuns did not run: last tick %v", d.lastTick)
	}
	if !strings.Contains(out.String(), "r: bd unavailable") {
		t.Errorf("tickRepo did not run; output:\n%s", out)
	}

	// The next tick, when a probe would be due again, starts none.
	now = now.Add(LimitCheck)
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
	if _, ok := c.LimitUntil["claude"]; ok {
		t.Errorf("limits %v after the probe, want claude's lifted", c.LimitUntil)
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
	fb := &fakeBackend{probe: func(ctx context.Context, _ string) (agent.Result, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(10 * time.Millisecond) // a slow exit: Shutdown waits for it
		ended = true
		return agent.Result{}, nil
	}}
	d := New(&config.Global{}, nil, map[string]agent.Backend{"claude": fb}, nil, nil)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	d.limitModel["claude"] = "claude:claude-opus-5-5"
	snapshot, err := d.Control.Update(func(c *config.Control) { c.LimitUntil = map[string]time.Time{"claude": until} })
	if err != nil {
		t.Fatal(err)
	}
	d.Now = func() time.Time { return now }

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
	if !c.LimitUntil["claude"].Equal(until) {
		t.Errorf("claude limit until %v after Shutdown, want %v", c.LimitUntil["claude"], until)
	}
}

// Resuming by hand lifts the usage limits too: the lead resumes after
// resetting a limit with the provider.
func TestResumeLiftsLimits(t *testing.T) {
	repo := t.TempDir()
	ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	if _, err := ctrl.Update(func(c *config.Control) {
		c.Paused = true
		c.LimitUntil = map[string]time.Time{"claude": time.Now().Add(time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	Pause(ctrl, []*Repo{{Name: "r", Path: repo, Log: events.Open(repo, "r")}}, false)
	c, err := ctrl.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Paused || len(c.LimitUntil) != 0 {
		t.Errorf("after resume: paused %v, limits %v", c.Paused, c.LimitUntil)
	}
}
