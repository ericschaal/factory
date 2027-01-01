package pipeline

import (
	"fmt"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

const dropNoticeLimit = 160

// DropRequestReply returns the dispatcher's reply to a drop request for b,
// tagged tag, at step.
func DropRequestReply(tag string, step DropStep, b *beadtype.Bead) string {
	switch step {
	case DropClosed:
		return DropClosedReply(tag, b.CloseReason)
	case DropStopRun:
		return fmt.Sprintf("%s: drop under way; stopping its run %s.", tag, b.Assignee)
	case DropWaitRun:
		return fmt.Sprintf("%s: drop under way; it waits for %s to let go of the bead.", tag, b.Assignee)
	default:
		return tag + ": drop under way."
	}
}

// DropTerminalReply returns the terminal's reply after requesting a drop for
// a bead tagged tag; running reports whether the dispatcher is running.
func DropTerminalReply(tag string, running bool) string {
	when := "on its next tick"
	if !running {
		when = "when factory run starts"
	}
	return tag + ": drop requested; the dispatcher checks its PR and processes the request " + when + "."
}

// DropClosedReply says why a closed bead tagged tag cannot be dropped.
func DropClosedReply(tag, closeReason string) string {
	switch ClosedAs(closeReason) {
	case ClosedMerged:
		return tag + " already merged: too late to drop it."
	case ClosedDropped:
		return tag + " is already dropped."
	default:
		return tag + " is already closed: " + OneLine(closeReason, dropNoticeLimit)
	}
}

// DropMergedFirstNotice returns the notice sent when a bead's PR merged before
// the drop could close it.
func DropMergedFirstNotice(tag, prURL string) string {
	return tag + " merged before the drop could close its PR " + prURL + ", so it was not dropped."
}

// DropFailedNotice returns the event detail used to suppress repeat notices,
// the notice line and the body for a drop that failed with err.
func DropFailedNotice(err error) (detail, line string, body []string) {
	detail = OneLine(err.Error(), dropNoticeLimit)
	return detail, "Your drop failed: " + detail, []string{
		"The factory tries it again each tick; until it goes through, the bead waits.",
	}
}
