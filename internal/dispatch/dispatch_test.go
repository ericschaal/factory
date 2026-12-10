package dispatch

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/github"
)

// fakeClock is a test clock whose time can move while the dispatcher's
// goroutines read it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Add moves the clock on by d and returns the new time.
func (c *fakeClock) Add(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

func TestNow(t *testing.T) {
	fixed := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		d     func() *Dispatcher
		fixed bool
	}{
		{"struct literal falls back to time.Now", func() *Dispatcher { return &Dispatcher{} }, false},
		{"New uses time.Now", func() *Dispatcher { return New(nil, nil, nil, nil, nil) }, false},
		{"SetNow(nil) falls back to time.Now", func() *Dispatcher {
			d := &Dispatcher{}
			d.SetNow(func() time.Time { return fixed })
			d.SetNow(nil)
			return d
		}, false},
		{"SetNow replaces it", func() *Dispatcher {
			d := &Dispatcher{}
			d.SetNow(func() time.Time { return fixed })
			return d
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := time.Now()
			got := c.d().Now()
			if c.fixed {
				if !got.Equal(fixed) {
					t.Errorf("Now() = %v, want %v", got, fixed)
				}
				return
			}
			if got.Before(before) || got.After(time.Now()) {
				t.Errorf("Now() = %v, not the wall clock", got)
			}
		})
	}
}

// A clock replaced while a goroutine reads it is no data race under -race.
func TestSetNowWhileRead(_ *testing.T) {
	d := &Dispatcher{}
	clock := newFakeClock(time.Unix(0, 0))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			d.Now()
		}
	}()
	for range 100 {
		d.SetNow(clock.Now)
		clock.Add(time.Second)
	}
	<-done
}

// The default branch, merge methods and required checks come from GitHub; a
// read that fails keeps what the last one gave.
func TestLoadRules(t *testing.T) {
	gh := &fakeGitHub{rules: github.Rules{MergeMethods: []string{"squash"}, RequiredChecks: []string{"go"}}}
	r := NewRepo(t.TempDir(), &config.Repo{Models: config.DefaultModels()})
	r.GH = gh
	if r.Branch() != "" {
		t.Fatalf("branch %q before a read", r.Branch())
	}
	for _, c := range []struct {
		name    string
		err     string
		wantErr bool
	}{
		{"read", "", false},
		{"GitHub unreachable", "no answer", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			gh.rulesErr = c.err
			if err := r.LoadRules(context.Background()); (err != nil) != c.wantErr {
				t.Fatalf("err = %v", err)
			}
			p := r.policy(true)
			if r.Branch() != "main" || !slices.Equal(r.RequiredChecks(), []string{"go"}) ||
				p.DefaultBranch != "main" || !slices.Equal(p.MergeMethods, []string{"squash"}) {
				t.Errorf("branch %q, checks %v, policy %+v", r.Branch(), r.RequiredChecks(), p)
			}
		})
	}
}
