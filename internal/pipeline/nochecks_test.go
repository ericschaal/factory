package pipeline

import (
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
)

func TestNoChecks(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	old, recent := now.Add(-NoChecksAfter-time.Minute), now.Add(-time.Minute)
	checked := pr("h1")
	checked.Checks = []github.Check{{Typename: "CheckRun", Name: "go", Status: "QUEUED"}}
	closed := pr("h1")
	closed.State = "CLOSED"
	conflict := pr("h1")
	conflict.Mergeable = "CONFLICTING"
	cases := []struct {
		name    string
		stage   string
		pr      *github.PR
		updated time.Time
		want    bool
	}{
		{"no checks for long", beads.StageCI, pr("h1"), old, true},
		{"no checks yet", beads.StageCI, pr("h1"), recent, false},
		{"a check reported", beads.StageCI, checked, old, false},
		{"not at ci", beads.StageReview, pr("h1"), old, false},
		{"no PR", beads.StageCI, nil, old, false},
		{"closed PR", beads.StageCI, closed, old, false},
		{"conflicting PR", beads.StageCI, conflict, old, false},
		{"no record", beads.StageCI, pr("h1"), time.Time{}, false},
	}
	for _, c := range cases {
		v := View{Bead: bead("b", c.stage), PR: c.pr, State: State{Updated: c.updated}}
		if got := NoChecks(v, now); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
