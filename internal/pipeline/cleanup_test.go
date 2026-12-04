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

func TestLeftoverBranches(t *testing.T) {
	cases := []struct {
		name, branch string
		worktrees    map[string]bool
		status       map[string]string // nil: the bead cannot be read
		want         []string
	}{
		{"closed with no worktree", "bead/b-1", nil, map[string]string{"b-1": "closed"}, []string{"b-1"}},
		{"closed with a worktree", "bead/b-1", map[string]bool{"b-1": true}, map[string]string{"b-1": "closed"}, nil},
		{"open", "bead/b-1", nil, map[string]string{"b-1": "open"}, nil},
		{"in progress", "bead/b-1", nil, map[string]string{"b-1": "in_progress"}, nil},
		{"bead cannot be read", "bead/b-1", nil, nil, nil},
		{"another bead's worktree", "bead/b-1", map[string]bool{"b-2": true}, map[string]string{"b-1": "closed"}, []string{"b-1"}},
		{"not a bead branch", "b-1", nil, map[string]string{"b-1": "closed"}, nil},
		{"other prefix", "feature/b-1", nil, map[string]string{"b-1": "closed"}, nil},
		{"bare prefix", "bead/", nil, map[string]string{"": "closed"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := LeftoverBranches([]string{c.branch}, c.worktrees, c.status)
			if !slices.Equal(got, c.want) {
				t.Errorf("LeftoverBranches(%q, %v, %v) = %v, want %v", c.branch, c.worktrees, c.status, got, c.want)
			}
		})
	}
}
