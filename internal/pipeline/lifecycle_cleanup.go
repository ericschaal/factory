package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// ClosedLeftovers clears pending work. A merge keeps its stage as history.
// For drops the stored reason identifies which labels to strip even after
// a restart. Only persist State when writeState is true, since a bead can
// have labels without ever having had dispatcher metadata.
func ClosedLeftovers(b *beadtype.Bead, s State) (u LifecycleUpdate, writeState, left bool) {
	if b.Status != beadtype.StatusClosed {
		return LifecycleUpdate{}, false, false
	}
	var remove []string
	writeState = s.pendingPlan()
	if ClosedAs(b.CloseReason) == ClosedDropped {
		remove = DropLabels(b)
		writeState = writeState || len(s.ObservedPaths) > 0
		s.ObservedPaths = nil
	} else if hasPending(b, s) {
		remove = slices.Clone(pendingLabels)
	}
	if len(remove) == 0 && !writeState {
		return LifecycleUpdate{}, false, false
	}
	s.Planning, s.ReplanFailed, s.PlanEdit = nil, "", nil
	return LifecycleUpdate{Status: beadtype.StatusClosed, Remove: remove, State: s}, writeState, true
}

// LegacyLater says whether bead b, with state s, carries the Later encoding
// taking a bead back from the planner used to write, set-aside without the
// deferred status, and the update that rewrites it to the one encoding
// (setAsideLifecycle). The planner's questions it was taken back with go, as
// Not now takes them, and so does the failure of a replan that was running
// when it was taken back, and the hold of a bead taken back while it waited
// for the lead's answer. A bead that is somewhere else by now (staged, held
// by someone or closed) only loses the label, so it stays where it is.
// writeState says whether the update changes the stored state, as
// ClosedLeftovers says it.
func LegacyLater(b *beadtype.Bead, s State) (u LifecycleUpdate, writeState, old bool) {
	if !b.Has(beadtype.SetAside) || b.Status == beadtype.StatusDeferred {
		return LifecycleUpdate{}, false, false
	}
	// Blocked: taken back from a replan asked for on a bead that was blocked,
	// which kept its status and its hold.
	backlog := b.Status == beadtype.StatusOpen || b.Status == beadtype.StatusBlocked
	if !backlog || b.Stage() != "" || b.Assignee != "" {
		return LifecycleUpdate{Status: b.Status, Remove: []string{beadtype.SetAside}, State: s}, false, true
	}
	// The fields Later changes.
	writeState = s.V != StateVersion || s.Planning != nil || s.Answer != "" || s.ReplanFailed != "" || s.PlanRounds != 0
	return LifecycleUpdate{Status: beadtype.StatusDeferred, Remove: append(SetAsideRemoves(b), beadtype.NeedsHuman), State: Later(s)}, writeState, true
}
