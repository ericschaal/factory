package pipeline

import (
	"testing"
	"time"
)

func TestAwakeDelta(t *testing.T) {
	t.Parallel()
	const interval = 10 * time.Second
	for _, c := range []struct {
		name     string
		lastTick time.Time
		want     time.Duration
	}{
		{"first tick", time.Time{}, 0},
		{"normal gap", t0.Add(-12 * time.Second), 12 * time.Second},
		{"long gap", t0.Add(-time.Hour), 20 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := AwakeDelta(c.lastTick, t0, interval); got != c.want {
				t.Errorf("AwakeDelta = %v, want %v", got, c.want)
			}
		})
	}
}

func TestShouldTimeoutRun(t *testing.T) {
	t.Parallel()
	const timeout = time.Minute
	for _, c := range []struct {
		name     string
		active   time.Duration
		timedOut bool
		want     bool
	}{
		{"below timeout", timeout - time.Nanosecond, false, false},
		{"at timeout", timeout, false, false},
		{"past timeout", timeout + time.Nanosecond, false, true},
		{"already timed out", timeout + time.Nanosecond, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ShouldTimeoutRun(c.active, timeout, c.timedOut); got != c.want {
				t.Errorf("ShouldTimeoutRun = %v, want %v", got, c.want)
			}
		})
	}
}
