package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestLaunchFailure(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"fetch failed", fmt.Errorf("git fetch: %w: %w", ErrNetwork, errors.New("exit status 128")), Interrupted},
		{"network, wrapped twice", fmt.Errorf("prepare: %w", fmt.Errorf("find PR: %w", ErrNetwork)), Interrupted},
		{"dispatcher stopping", fmt.Errorf("git fetch: %w", context.Canceled), Interrupted},
		{"setup failed", errors.New(`setup "make" failed: exit status 2`), Failed},
		{"unknown provider", errors.New(`unknown provider "missing"`), Failed},
		{"deadline is no network mark", context.DeadlineExceeded, Failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := LaunchFailure(c.err); got != c.want {
				t.Errorf("LaunchFailure(%v) = %s, want %s", c.err, got, c.want)
			}
		})
	}
}

func TestExpiredLimits(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits map[string]time.Time
		want   []string
	}{
		{"none", nil, nil},
		{"none expired", map[string]time.Time{"claude": t0.Add(time.Hour)}, nil},
		{"one expired", map[string]time.Time{"claude": t0.Add(-time.Hour)}, []string{"claude"}},
		{"one expired, one held", map[string]time.Time{"claude": t0.Add(time.Hour), "codex": t0.Add(-time.Minute)}, []string{"codex"}},
		{"exactly at now", map[string]time.Time{"claude": t0}, []string{"claude"}},
		{"sorted", map[string]time.Time{"codex": t0, "agy": t0, "claude": t0}, []string{"agy", "claude", "codex"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ExpiredLimits(c.limits, t0); !slices.Equal(got, c.want) {
				t.Errorf("ExpiredLimits = %v, want %v", got, c.want)
			}
		})
	}
}

func TestProbesDue(t *testing.T) {
	every := 5 * time.Minute
	for _, c := range []struct {
		name   string
		limits map[string]time.Time
		probed map[string]time.Time
		want   []string
	}{
		{"none", nil, nil, nil},
		{"never probed", map[string]time.Time{"claude": t0.Add(time.Hour)}, nil, []string{"claude"}},
		{"probed recently", map[string]time.Time{"claude": t0.Add(time.Hour)}, map[string]time.Time{"claude": t0.Add(-time.Minute)}, nil},
		{"probed an interval ago", map[string]time.Time{"claude": t0.Add(time.Hour)}, map[string]time.Time{"claude": t0.Add(-every)}, []string{"claude"}},
		{"already reset", map[string]time.Time{"claude": t0.Add(-time.Minute)}, nil, nil},
		{"sorted", map[string]time.Time{"claude": t0.Add(time.Hour), "agy": t0.Add(time.Hour)}, nil, []string{"agy", "claude"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ProbesDue(c.limits, c.probed, t0, every); !slices.Equal(got, c.want) {
				t.Errorf("ProbesDue = %v, want %v", got, c.want)
			}
		})
	}
}
