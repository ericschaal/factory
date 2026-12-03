package dispatch

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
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
	for _, c := range []struct {
		name      string
		probe     func(d *Dispatcher) func(string) (agent.Result, error) // nil: the probe fails
		probedAgo time.Duration
		wantProbe bool
		wantUntil time.Time // zero: lifted
	}{
		{"reset early", func(*Dispatcher) func(string) (agent.Result, error) {
			return func(string) (agent.Result, error) { return agent.Result{}, nil }
		}, LimitCheck, true, time.Time{}},
		{"still limited", func(*Dispatcher) func(string) (agent.Result, error) {
			return func(string) (agent.Result, error) { return agent.Result{Err: &agent.LimitError{}}, nil }
		}, LimitCheck, true, until},
		{"probe failed", nil, LimitCheck, true, until},
		{"probed recently", func(*Dispatcher) func(string) (agent.Result, error) {
			return func(string) (agent.Result, error) { return agent.Result{}, nil }
		}, time.Minute, false, until},
		{"limit set during the probe", func(d *Dispatcher) func(string) (agent.Result, error) {
			return func(string) (agent.Result, error) {
				_, err := d.Control.Update(func(c *config.Control) { c.LimitUntil["claude"] = until.Add(time.Hour) })
				return agent.Result{}, err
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
			if _, held := snapshot.LimitUntil["claude"]; held && c.wantUntil.IsZero() {
				t.Errorf("the tick's snapshot still holds the lifted limit")
			}
		})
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
