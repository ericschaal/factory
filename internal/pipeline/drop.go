package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

// DropStep is what the tick does with a bead that carries a drop request
// (beadtype.DropRequested).
type DropStep int

const (
	// DropNow: nothing holds the bead; drop it this tick.
	DropNow DropStep = iota
	// DropWaitRun: a claim no live run of this dispatcher holds (someone by
	// hand, or a run recover has not freed yet); the drop waits until it is
	// released, so no branch is deleted under it.
	DropWaitRun
	// DropStopRun: a live run of this dispatcher is running on the bead
	// (whether or not it still holds the claim); stop it. Its end frees any
	// claim it holds without applying anything, and a later tick drops the
	// bead.
	DropStopRun
	// DropClosed: the bead is closed already, dropped, merged or otherwise.
	DropClosed
)

// LeadDrop is why a bead the lead asked to drop is dropped.
const LeadDrop = "the lead asked for it"

// DropRequest decides a bead with a drop request, from the bead as listed
// just now; live says whether this dispatcher has a live run on the bead.
func DropRequest(b *beadtype.Bead, live bool) DropStep {
	switch {
	case b.Status == beadtype.StatusClosed:
		return DropClosed
	case live:
		return DropStopRun
	case b.Status == beadtype.StatusInProgress || b.Assignee != "":
		return DropWaitRun
	}
	return DropNow
}

// DropPR decides the drop step from the bead's PR as just read: a PR that
// merged first is closed out as merged (PostMerge), anything else is
// dropped.
func DropPR(pr *ghtype.PR, why string) Action {
	if pr != nil && pr.State == ghtype.PRMerged {
		return PostMerge{}
	}
	return Drop{Reason: why}
}

// Undropped is bs without the beads the lead asked to drop, in a new slice.
// The drop step lists those beads itself and carries them out first; every
// other step works from lists Undropped returns, so none checks for the
// request on its own.
func Undropped(bs []beadtype.Bead) []beadtype.Bead {
	return slices.DeleteFunc(slices.Clone(bs), func(b beadtype.Bead) bool { return b.Has(beadtype.DropRequested) })
}

// DropRequests is the beads in bs the lead asked to drop, in a new slice.
func DropRequests(bs []beadtype.Bead) []beadtype.Bead {
	return slices.DeleteFunc(slices.Clone(bs), func(b beadtype.Bead) bool { return !b.Has(beadtype.DropRequested) })
}

// DropLabels returns the stage labels and lifecycle markers to strip from b on drop.
func DropLabels(b *beadtype.Bead) []string {
	var out []string
	for _, l := range b.Labels {
		if strings.HasPrefix(l, "stage:") || slices.Contains(lifecycleMarkers, l) ||
			b.Status == beadtype.StatusClosed && slices.Contains(pendingLabels, l) {
			out = append(out, l)
		}
	}
	return out
}

// DropLabelsBeforeClose is the part of DropLabels(b) a drop strips before
// it closes b. Whatever makes the next tick retry the drop stays until b is
// closed: drop-requested on a bead with a request, and otherwise its stage
// (a PR closed on GitHub is found through it). The rest go after the close.
func DropLabelsBeforeClose(b *beadtype.Bead) []string {
	if !b.Has(beadtype.DropRequested) {
		return nil
	}
	return slices.DeleteFunc(DropLabels(b), func(l string) bool { return l == beadtype.DropRequested })
}

// DependentStep is what a drop does with a bead the dropped bead blocks:
// closing the dropped bead satisfies the dependency in bd, so a dependent
// queued for implement would be built on work that never landed.
type DependentStep int

const (
	// DependentSkip: closed, or unclaimed with no stage that this drop did
	// not take off; nothing will build it, so nothing to do or say.
	DependentSkip DependentStep = iota
	// DependentUnready: open, unclaimed, at stage:implement; the stage comes
	// off, so it is not ready until the lead re-plans it.
	DependentUnready
	// DependentLeave: claimed, waiting, or past stage:implement; it is left
	// as it is and named to the lead.
	DependentLeave
	// DependentUnreadied: this drop took stage:implement off on this
	// attempt or an earlier one.
	DependentUnreadied
)

// DropDependent decides a bead that a dropped bead blocks, from the bead as
// read just now; putBack says whether an earlier try of this drop took its
// stage:implement off.
func DropDependent(b *beadtype.Bead, putBack bool) DependentStep {
	switch {
	case b.Status == beadtype.StatusClosed:
		return DependentSkip
	case b.Status == beadtype.StatusOpen && b.Assignee == "" && b.Stage() == beadtype.StageImplement:
		return DependentUnready
	case b.Status == beadtype.StatusOpen && b.Assignee == "" && b.Stage() == "" && putBack:
		return DependentUnreadied
	case b.Assignee == "" && b.Stage() == "":
		return DependentSkip
	}
	return DependentLeave
}

// DependentOutcome pairs the bead as read with the final step after any guarded write.
type DependentOutcome struct {
	Bead *beadtype.Bead
	Step DependentStep
}

// DependentNotice returns the dependent lines of a drop notice in input order.
func DependentNotice(outcomes []DependentOutcome) []string {
	var lines []string
	for _, outcome := range outcomes {
		dep := outcome.Bead
		switch outcome.Step {
		case DependentUnreadied:
			lines = append(lines, fmt.Sprintf("Not ready any more, as it builds on this: %s %q", dep.ID, dep.Title))
		case DependentLeave:
			where := strings.TrimSpace(strings.TrimPrefix(dep.Stage(), "stage:") + " " + dep.Status)
			if dep.Assignee != "" {
				where += ", held by " + dep.Assignee
			}
			lines = append(lines, fmt.Sprintf("Left as it is (%s): %s %q", where, dep.ID, dep.Title))
		}
	}
	if len(lines) > 0 {
		lines = append(lines, "Re-plan or drop them.")
	}
	return lines
}

// The close reasons the dispatcher writes, and how a closed bead was closed.
const (
	ClosedMerged      = "merged"
	ClosedDropped     = "dropped"
	droppedPrefix     = "Dropped: "
	mergedPrefix      = "Merged in "
	alreadyDonePrefix = "Already done: "
	cannotReproPrefix = "Cannot reproduce: "
)

// The bead.closed details of a bead an implement run closed.
const (
	ClosedAlreadyDone     = "already done"
	ClosedCannotReproduce = "cannot reproduce"
)

// DroppedReason is the close reason of a bead dropped for why.
func DroppedReason(why string) string { return droppedPrefix + why }

// AlreadyDoneReason is the close reason of a bead whose work is already on
// the base branch, citing evidence.
func AlreadyDoneReason(evidence string) string {
	return alreadyDonePrefix + strings.TrimSpace(evidence)
}

// CannotReproduceReason is the close reason of a bug an implement run could
// not reproduce, saying what it tried.
func CannotReproduceReason(tried string) string {
	return cannotReproPrefix + strings.TrimSpace(tried)
}

// MergedReason is the close reason of a bead whose PR url merged as sha
// ("" when unknown).
func MergedReason(url, sha string) string {
	if sha == "" {
		return mergedPrefix + url
	}
	return mergedPrefix + url + " as " + sha
}

// ClosedAs says how a closed bead was closed, from its close reason:
// ClosedMerged, ClosedDropped, or "" for anything else. Drops closed before
// DroppedReason existed said "Dropped by the lead" or "... was closed
// without merging".
func ClosedAs(reason string) string {
	switch {
	case strings.HasPrefix(reason, mergedPrefix):
		return ClosedMerged
	case strings.HasPrefix(reason, "Dropped"), strings.HasSuffix(reason, "was closed without merging"):
		return ClosedDropped
	}
	return ""
}
