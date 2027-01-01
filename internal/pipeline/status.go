package pipeline

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// WithStatus is the beads in bs with status, in a new slice: a tick lists
// beads once and splits them by status.
func WithStatus(bs []beadtype.Bead, status string) []beadtype.Bead {
	return slices.DeleteFunc(slices.Clone(bs), func(b beadtype.Bead) bool { return b.Status != status })
}

// Need is what a bead needs from the lead, as status opens with it.
type Need int

const (
	NeedNothing Need = iota
	// NeedDropFailed: the drop the lead asked for failed.
	NeedDropFailed
	// NeedAnswer: the bead waits for the lead's answer.
	NeedAnswer
	// NeedMergeLook: the lead merges by hand, so the bead needs them if
	// MergeLine finds its PR ready to merge.
	NeedMergeLook
)

// NeedOf is what bead b needs from the lead; dropFailed says a drop of it
// failed. A requested drop comes before everything else about the bead: there
// is nothing left to answer or merge on a bead that is going away.
func NeedOf(b *beadtype.Bead, dropFailed, autoMerge bool) Need {
	switch {
	case b.Has(beadtype.DropRequested) && dropFailed:
		return NeedDropFailed
	case b.Has(beadtype.DropRequested):
		return NeedNothing
	case b.Has(beadtype.NeedsHuman):
		return NeedAnswer
	case b.Stage() == beadtype.StageMerge && b.Status == beadtype.StatusOpen && !autoMerge:
		return NeedMergeLook
	}
	return NeedNothing
}

// StateRecoveryHint is how the lead recovers bead b when its saved state cannot
// be read: what a reset loses at b's stage, then the commands. Its advice to
// drop and re-adopt holds only then, as dropping a bead whose state can be read
// closes the PR it adopted. A requested drop goes through without the state
// unless the PR merged first, so that is the drop it explains how to finish.
func StateRecoveryHint(b *beadtype.Bead) string {
	reset := fmt.Sprintf("bd update %s --unset-metadata %s", b.ID, beadtype.MetaKey)
	if b.Has(beadtype.DropRequested) {
		return "Its PR had already merged when the drop ran, and the cleanup needs the saved progress. " +
			"A reset loses any follow-ups not filed yet. To reset it and let the cleanup finish: " + reset
	}
	const prWarning = "If this bead adopted an existing branch, do not reset it. Drop the bead, which leaves the branch and its PR open, " +
		"then plan a new bead that adopts the branch. " +
		"A reset loses the saved PR reference, so the factory then looks up the PR by the bead's own branch name. "
	asks := b.Has(beadtype.NeedsHuman)
	prompt := "To start it over: "
	switch b.Stage() {
	case beadtype.StageChanges:
		prompt = prWarning + "A reset also clears review and CI requests. "
		if asks {
			prompt += "Say what to change in your answer. "
		}
		prompt += "To reset: "
	case beadtype.StageCI, beadtype.StageReview, beadtype.StageMerge:
		prompt = prWarning + "To reset: "
	}
	answer := ""
	if asks {
		answer = fmt.Sprintf(`, then factory answer %s "<what to do>"`, b.ID)
	}
	return prompt + reset + answer + ", or drop it: factory drop " + b.ID
}

// leadDetailMax is the rune limit on a single-line detail in a LeadItem.
const leadDetailMax = 160

// LeadItem is one thing that needs the lead, with the one action it needs.
type LeadItem struct {
	Bead, Title string
	Action      string // what to do or look at; a goal's Bead is the goal's id, a repo's its name
	Detail      string
	Link        string
}

// BeadLeadItem is the item for bead b when NeedOf reports a need that requires
// no GitHub observation (a failed drop or a question). Otherwise ok is false.
func BeadLeadItem(b *beadtype.Bead, dropFailed, autoMerge bool) (LeadItem, bool) {
	switch NeedOf(b, dropFailed, autoMerge) {
	case NeedDropFailed:
		return LeadItem{
			Bead:   b.ID,
			Title:  b.Title,
			Action: "drop failed",
			Detail: "the factory tries again each tick; look at why (factory logs)",
		}, true
	case NeedAnswer:
		it := LeadItem{Bead: b.ID, Title: b.Title, Action: "answer"}
		if s, _, err := LoadState(b); err != nil {
			it.Detail = "could not read the question: " + OneLine(err.Error(), leadDetailMax) + ". " + StateRecoveryHint(b)
		} else {
			it.Link = s.PR
			if s.Question != nil {
				it.Detail = OneLine(s.Question.Proposal, leadDetailMax)
			}
		}
		return it, true
	}
	return LeadItem{}, false
}

// MergeLeadItem is the item for a bead whose PR is ready to merge by hand.
func MergeLeadItem(b *beadtype.Bead, pr *ghtype.PR) LeadItem {
	return LeadItem{
		Bead:   b.ID,
		Title:  b.Title,
		Action: fmt.Sprintf("merge #%d", pr.Number),
		Link:   pr.URL,
	}
}

// UncheckedMergeLeadItem is the item for a bead whose PR may be ready to merge
// by hand, which err kept status from finding out. The link uses the observed
// PR URL when available, falling back to the PR URL stored in state.
func UncheckedMergeLeadItem(b *beadtype.Bead, v View, err error) LeadItem {
	pr := v.State.PR
	if v.PR != nil && v.PR.URL != "" {
		pr = v.PR.URL
	}
	return LeadItem{
		Bead:   b.ID,
		Title:  b.Title,
		Action: "not checked",
		Detail: "could not check whether it is ready to merge: " + OneLine(err.Error(), leadDetailMax),
		Link:   pr,
	}
}

// UncheckedBeadsLeadItem is the item for a repo whose beads could not be read.
func UncheckedBeadsLeadItem(repo string, err error) LeadItem {
	return uncheckedRepoLeadItem(repo, "beads", err)
}

// UncheckedGoalsLeadItem is the item for a repo whose goals could not be read.
func UncheckedGoalsLeadItem(repo string, err error) LeadItem {
	return uncheckedRepoLeadItem(repo, "goals", err)
}

func uncheckedRepoLeadItem(repo, what string, err error) LeadItem {
	return LeadItem{
		Bead:   repo,
		Title:  what,
		Action: "not checked",
		Detail: "could not check whether any need you: " + OneLine(err.Error(), leadDetailMax),
	}
}

// IdleGoalLeadItem is the item for a goal whose work has closed with no recent
// activity, asking the lead whether it is done.
func IdleGoalLeadItem(g contract.Goal) LeadItem {
	return LeadItem{
		Bead:   g.ID,
		Title:  g.Goal,
		Action: "goal done?",
		Detail: fmt.Sprintf("its work has all closed, none for a week; factory goal done %s, or factory goal not-yet %s", g.ID, g.ID),
	}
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
		if !x.Has(beadtype.DropRequested) && !activeInQueue(x) {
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
