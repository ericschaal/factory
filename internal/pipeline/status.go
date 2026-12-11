package pipeline

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// WithStatus is the beads in bs with status, in a new slice: a tick lists
// beads once and splits them by status.
func WithStatus(bs []beadtype.Bead, status string) []beadtype.Bead {
	return slices.DeleteFunc(slices.Clone(bs), func(b beadtype.Bead) bool { return b.Status != status })
}

// StatusRow is one bead listed in a repo's status output.
type StatusRow struct {
	ID, Title, Stage, Word, PR string
}

// RepoStatus is what one repo's status reports: the beads to list in display
// order and the counts of beads waiting to start or waiting for planning.
type RepoStatus struct {
	Listed    []StatusRow
	Slot      int            // queued beads waiting for an agent slot
	Dep       int            // queued beads waiting on an open dependency
	Work      map[string]int // resource -> queued beads waiting on its holder
	ToApprove int            // shaped Backlog beads that name a risk, waiting for the lead's yes
	Unplanned int            // open beads with no stage, waiting for planning
}

// Status partitions a repo's listed beads into the rows to print (ordered by
// stage from merge down to implement, then by id) and the counts of beads
// waiting to start or waiting for planning. prs maps bead id to its PR URL;
// ready is the set of dependency-met bead ids, or nil when unknown; holders
// maps resources to their holders (WorkHolders).
func Status(all []beadtype.Bead, prs map[string]string, ready map[string]bool, holders map[string]string, paths bool) RepoStatus {
	sorted := slices.Clone(all)
	rank := make(map[string]int, len(beadtype.Stages))
	for i, s := range beadtype.Stages {
		rank[s] = i // sorted high first: merge first, implement last
	}
	slices.SortStableFunc(sorted, func(a, b beadtype.Bead) int {
		return cmp.Or(cmp.Compare(rank[b.Stage()], rank[a.Stage()]), strings.Compare(a.ID, b.ID))
	})
	var out RepoStatus
	for i := range sorted {
		x := &sorted[i]
		if Unplanned(x) && !x.Has(beadtype.DropRequested) {
			out.Unplanned++ // follow-ups, flaky checks, discovered: not planned yet
		}
		if Shaped(x) && len(beadtype.Unapproved(x.Labels)) > 0 {
			out.ToApprove++
		}
		if !x.Has(beadtype.DropRequested) && (!Dispatchable(x) || x.Has(beadtype.NeedsHuman)) {
			continue // a bead waiting on the lead is in the section above
		}
		word := statusWord(x)
		pr := prs[x.ID]
		if word == "queued" && pr == "" { // not started: counted, not listed
			var wait WorkWait
			if x.Stage() == beadtype.StageImplement {
				wait = workWait(x, holders, paths)
			}
			switch {
			case ready != nil && !ready[x.ID]:
				out.Dep++
			case wait.Holder != "":
				if out.Work == nil {
					out.Work = map[string]int{}
				}
				out.Work[wait.Resource]++
			default:
				out.Slot++
			}
			continue
		}
		out.Listed = append(out.Listed, StatusRow{
			ID:    x.ID,
			Title: x.Title,
			Stage: x.Stage(),
			Word:  word,
			PR:    pr,
		})
	}
	return out
}

// statusWord says what a pipeline bead is doing now: the lead asked to drop
// it (dropping), an agent is working on it, someone holds it by hand (a
// claim, or blocked without a question), it waits to start (queued: Status
// splits unstarted queued beads into waiting for an agent slot, a dependency,
// or an area), or it waits on CI or the merge line (waiting). A bead waiting
// on the lead is not in the list.
func statusWord(b *beadtype.Bead) string {
	switch {
	case b.Has(beadtype.DropRequested):
		return "dropping"
	case b.Status == beadtype.StatusInProgress && strings.HasPrefix(b.Assignee, runrec.RunPrefix):
		return "working"
	case b.Status == beadtype.StatusInProgress:
		return "held:" + b.Assignee
	case b.Status == beadtype.StatusBlocked:
		return "held"
	}
	switch b.Stage() {
	case beadtype.StageImplement, beadtype.StageChanges, beadtype.StageReview:
		return "queued"
	}
	return "waiting"
}
