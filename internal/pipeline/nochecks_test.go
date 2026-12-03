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
		headAt  time.Time
		want    bool
	}{
		{"no checks for long", beads.StageCI, pr("h1"), old, time.Time{}, true},
		{"no checks yet", beads.StageCI, pr("h1"), recent, time.Time{}, false},
		{"a check reported", beads.StageCI, checked, old, time.Time{}, false},
		{"not at ci", beads.StageReview, pr("h1"), old, time.Time{}, false},
		{"no PR", beads.StageCI, nil, old, time.Time{}, false},
		{"closed PR", beads.StageCI, closed, old, time.Time{}, false},
		{"conflicting PR", beads.StageCI, conflict, old, time.Time{}, false},
		{"no record", beads.StageCI, pr("h1"), time.Time{}, time.Time{}, false},
		{"a new head restarts the clock", beads.StageCI, pr("h1"), old, recent, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := View{Bead: bead("b", c.stage), PR: c.pr, State: State{Updated: c.updated}, HeadAt: c.headAt}
			if got := NoChecks(v, now); got != c.want {
				t.Errorf("got %v", got)
			}
		})
	}
}

func TestRestartCI(t *testing.T) {
	if !RestartCI(View{BaseAhead: true}) || RestartCI(View{}) {
		t.Error("CI restarts only by updating a branch the base moved past")
	}
}
