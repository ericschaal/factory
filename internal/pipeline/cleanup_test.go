package pipeline

import (
	"slices"
	"testing"
)

func TestLeftovers(t *testing.T) {
	cases := []struct {
		name, entry string
		status      map[string]string // nil: the bead cannot be read
		clean       bool
	}{
		{"closed", "b-1", map[string]string{"b-1": "closed"}, true},
		{"open", "b-1", map[string]string{"b-1": "open"}, false},
		{"in progress", "b-1", map[string]string{"b-1": "in_progress"}, false},
		{"blocked", "b-1", map[string]string{"b-1": "blocked"}, false},
		{"deferred", "b-1", map[string]string{"b-1": "deferred"}, false},
		{"review worktree of a closed bead", "review-b-1", map[string]string{"review-b-1": "closed", "b-1": "closed"}, false},
		{"bead cannot be read", "b-1", nil, false},
		{"another bead closed", "b-1", map[string]string{"b-2": "closed"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Leftovers([]string{c.entry}, c.status)
			if want := c.clean; slices.Contains(got, c.entry) != want || len(got) > 1 {
				t.Errorf("Leftovers(%q, %v) = %v, want clean %v", c.entry, c.status, got, want)
			}
		})
	}
}
