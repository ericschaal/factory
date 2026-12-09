package dispatch

import (
	"sync"
	"testing"
	"time"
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
