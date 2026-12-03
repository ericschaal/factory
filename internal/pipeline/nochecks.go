package pipeline

import (
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
)

// NoChecksAfter is how long a PR head at stage ci may go without a single
// check before the lead hears of it. GitHub can drop the event that starts
// CI, and then no check ever comes.
const NoChecksAfter = 30 * time.Minute

// NoChecks reports whether the bead waits at stage ci on a PR head with no
// checks at all for longer than NoChecksAfter, timed from its latest record
// or the head's commit, whichever is later (an update or a push is a new
// head). It still waits: no checks is never green.
func NoChecks(v View, now time.Time) bool {
	since := v.State.Updated
	if v.HeadAt.After(since) {
		since = v.HeadAt
	}
	return v.Bead.Stage() == beads.StageCI && v.PR != nil && v.PR.State == github.PROpen && !conflicting(v.PR) &&
		len(v.PR.Checks) == 0 && !since.IsZero() && now.Sub(since) > NoChecksAfter
}

// RestartCI reports whether a head with no checks (NoChecks) is brought up
// to date with the base: the new head starts CI. With nothing to update, no
// generic trigger keeps the head, so the lead is told instead.
func RestartCI(v View) bool {
	return v.BaseAhead
}
