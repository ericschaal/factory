package pipeline

import (
	"slices"
	"testing"
)

func TestLeftoverBranches(t *testing.T) {
	cases := []struct {
		name, branch string
		status       map[string]string // nil: the bead cannot be read
		want         []string
	}{
		{"closed", "bead/b-1", map[string]string{"b-1": "closed"}, []string{"b-1"}},
		{"open", "bead/b-1", map[string]string{"b-1": "open"}, nil},
		{"in progress", "bead/b-1", map[string]string{"b-1": "in_progress"}, nil},
		{"blocked", "bead/b-1", map[string]string{"b-1": "blocked"}, nil},
		{"bead cannot be read", "bead/b-1", nil, nil},
		{"another bead closed", "bead/b-1", map[string]string{"b-2": "closed"}, nil},
		{"not a bead branch", "b-1", map[string]string{"b-1": "closed"}, nil},
		{"other prefix", "feature/b-1", map[string]string{"b-1": "closed"}, nil},
		{"bare prefix", "bead/", map[string]string{"": "closed"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := LeftoverBranches([]string{c.branch}, c.status)
			if !slices.Equal(got, c.want) {
				t.Errorf("LeftoverBranches(%q, %v) = %v, want %v", c.branch, c.status, got, c.want)
			}
		})
	}
}
