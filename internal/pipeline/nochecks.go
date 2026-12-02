package pipeline

import (
	"time"

	"github.com/ericschaal/factory/internal/beads"
)

// NoChecksAfter is how long a PR head at stage ci may go without a single
// check before the lead hears of it. GitHub can drop the event that starts
// CI, and then no check ever comes.
const NoChecksAfter = 30 * time.Minute

// NoChecks reports whether the bead waits at stage ci on a PR head with no
// checks at all for longer than NoChecksAfter, timed from its latest record.
// It still waits: no checks is never green.
func NoChecks(v View, now time.Time) bool {
	return v.Bead.Stage() == beads.StageCI && v.PR != nil && v.PR.State == "OPEN" && !conflicting(v.PR) &&
		len(v.PR.Checks) == 0 && !v.State.Updated.IsZero() && now.Sub(v.State.Updated) > NoChecksAfter
}
