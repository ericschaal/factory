package pipeline

import (
	"cmp"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Whose turn a Backlog bead is (Owner).
const (
	// OwnerNone: not a Backlog bead the lead or the planner moves on, such
	// as an epic (planned through its beads), or one past the Backlog.
	OwnerNone = ""
	// OwnerParked: set aside; nobody works on it until it is sent to the
	// planner.
	OwnerParked = "parked"
	// OwnerPlanner: with the dispatcher's planner.
	OwnerPlanner = "planner"
	// OwnerLead: the lead's to answer, retry, or send to the planner.
	OwnerLead = "lead"
	// OwnerReady: ready for the lead to select.
	OwnerReady = "ready"
)

// Owner is whose turn Backlog bead b is, with its state s. Every Backlog
// bead is somebody's turn: the board shows it, refinement sends only the
// planner's next beads from Parked and the lead's unasked ones, and nothing
// takes back the lead's turn.
func Owner(b *beadtype.Bead, s State) string {
	switch {
	case b.Status == beadtype.StatusClosed, b.Type == "epic", b.Stage() != "", b.Assignee != "":
		return OwnerNone
	case b.Has(beadtype.Replan):
		return OwnerPlanner
	case b.Has(beadtype.Ready):
		return OwnerReady
	case b.Has(beadtype.NeedsHuman), s.ReplanFailed != "", len(s.Planning) > 0:
		return OwnerLead
	case b.Status == beadtype.StatusDeferred:
		return OwnerParked
	}
	return OwnerLead
}

// Sendable says whether refinement may send Backlog bead b, with state s,
// to the planner: a parked bead, or one of the lead's that asks nothing,
// unless the lead set it aside. A bead that waits on the lead's answer, or
// whose planning failed, stays theirs.
func Sendable(b *beadtype.Bead, s State) bool {
	if b.Has(beadtype.SetAside) {
		return false
	}
	switch Owner(b, s) {
	case OwnerParked:
		return true
	case OwnerLead:
		return !b.Has(beadtype.NeedsHuman) && s.ReplanFailed == "" && len(s.Planning) == 0
	}
	return false
}

// NextReplan is the bead the planner takes next of those waiting (none
// empty): the lead's sends before refinement's, then the oldest first.
func NextReplan(waiting []beadtype.Bead) beadtype.Bead {
	return slices.MinFunc(waiting, func(a, b beadtype.Bead) int {
		if c := cmp.Compare(btoi(a.Has(RefineSent)), btoi(b.Has(RefineSent))); c != 0 {
			return c
		}
		return a.UpdatedAt.Compare(b.UpdatedAt)
	})
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Parked is a Backlog bead's state once the lead parks it: the planner's
// questions, the answers kept for it, a failed replan and the rounds of
// questions are off, so it is nobody's turn until the lead sends it to the
// planner again, which starts afresh.
func Parked(s State) State {
	s.V = StateVersion
	s.Planning, s.Answer, s.ReplanFailed, s.PlanRounds = nil, "", "", 0
	return s
}

// StaleParkedFor is how long a parked bead stays untouched before the board
// offers to drop it.
const StaleParkedFor = 14 * 24 * time.Hour

// StaleParked reports whether bead b, with state s, is a parked Backlog bead
// untouched for at least StaleParkedFor at now and not already being dropped.
func StaleParked(b *beadtype.Bead, s State, now time.Time) bool {
	return Owner(b, s) == OwnerParked && !b.Has(beadtype.DropRequested) && !b.UpdatedAt.IsZero() && now.Sub(b.UpdatedAt) >= StaleParkedFor
}
