package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
)

// ---- drops ----

// DropStep is what the tick does with a bead that carries a drop request
// (beads.DropRequested).
type DropStep int

const (
	// DropNow: nothing holds the bead; drop it this tick.
	DropNow DropStep = iota
	// DropWaitRun: a claim holds the bead (a run, or someone by hand); the
	// drop waits until it is released, so no branch is deleted under it.
	DropWaitRun
	// DropClosed: the bead is closed already, dropped, merged or otherwise.
	DropClosed
)

// LeadDrop is why a bead the lead asked to drop is dropped.
const LeadDrop = "the lead asked for it"

// DropRequest decides a bead with a drop request, from the bead as listed
// just now.
func DropRequest(b *beads.Bead) DropStep {
	switch {
	case b.Status == "closed":
		return DropClosed
	case b.Status == "in_progress" || b.Assignee != "":
		return DropWaitRun
	}
	return DropNow
}

// DropPR decides the drop step from the bead's PR as just read: a PR that
// merged first is closed out as merged (PostMerge), anything else is
// dropped.
func DropPR(pr *github.PR, why string) Action {
	if pr != nil && pr.State == github.PRMerged {
		return PostMerge{}
	}
	return Drop{Reason: why}
}

// The close reasons the dispatcher writes, and how a closed bead was closed.
const (
	ClosedMerged  = "merged"
	ClosedDropped = "dropped"
	droppedPrefix = "Dropped: "
	mergedPrefix  = "Merged in "
)

// DroppedReason is the close reason of a bead dropped for why.
func DroppedReason(why string) string { return droppedPrefix + why }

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
