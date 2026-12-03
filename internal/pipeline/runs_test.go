package pipeline

import (
	"slices"
	"testing"
	"time"
)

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
