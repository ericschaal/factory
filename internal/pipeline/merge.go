package pipeline

import (
	"errors"
	"fmt"
	"time"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// MergeDeadline is how long a merge GitHub accepted may leave the PR open
// before it is asked again: a merge queue can drop the PR and leave it open
// at the same head.
const MergeDeadline = 30 * time.Minute

// mergeTries is how many merges at one head may leave the PR open before
// the lead is asked.
const mergeTries = 2

// NextMerge decides when v, a PR at the head of the merge line or ready
// for the merge queue, is asked to merge with ask (a Merge or an Enqueue at
// its head), at now, from the merges at its PR head that left the PR open:
// an accepted merge gets MergeDeadline to land, a failed one is asked again
// once, and then the lead decides. A new head, or the lead's answer, starts
// over.
func NextMerge(v View, ask Action, now time.Time) Action {
	if v.PR.State == ghtype.PRMerged {
		return PostMerge{}
	}
	m := v.State.MergesAt(v.PR.HeadRefOid)
	switch {
	case m.Count == 0:
		return ask
	case m.Refused == "" && now.Sub(m.Last) < MergeDeadline:
		return Wait{Reason: "GitHub accepted the merge; waiting for the PR to merge"}
	case m.Count < mergeTries:
		return ask
	}
	return mergeEscalation(m, now)
}

// mergeEscalation asks the lead, at now, about merges at one head that
// left the PR open.
func mergeEscalation(m Merges, now time.Time) Escalate {
	options := []contract.Option{
		{Choice: "Fix the cause, then OK", Consequence: "the bead goes back to the merge line."},
		{Choice: "Merge the PR by hand, then OK", Consequence: "the bead is closed as merged."},
	}
	if m.Refused != "" {
		return Escalate{Mode: runrec.ModeMerge, Handoff: fmt.Sprintf("merge failed %d times at %s; GitHub refused the latest: %s", m.Count, m.Head, m.Refused),
			Question: &contract.Question{
				Proposal: "I'll try the merge again once you have cleared what GitHub refused, or close the bead if you merge it yourself.",
				Ask:      fmt.Sprintf("The merge failed %d times; GitHub refused the latest: %s", m.Count, m.Refused),
				Options:  options,
				Pick:     "A", Why: "the change was reviewed and is green."}}
	}
	return Escalate{Mode: runrec.ModeMerge, Handoff: fmt.Sprintf("merge asked %d times at %s since %s; GitHub accepted it and the PR is still open", m.Count, m.Head, m.First.UTC().Format(time.RFC3339)),
		Question: &contract.Question{
			Proposal: "I'll ask GitHub to merge it again once you have seen why it stayed open, or close the bead if you merge it yourself.",
			Ask: fmt.Sprintf("GitHub accepted the merge %d times, but the PR is still open %s after the first: a merge queue may have dropped it.",
				m.Count, now.Sub(m.First).Round(time.Minute)),
			Options: options,
			Pick:    "A", Why: "the change was reviewed and is green."}}
}

// MergeHeldNotice is whether the lead hears that a stage:merge bead could not
// be observed (err), given whether it also failed to observe on the previous
// tick. A network error or an unfetched head usually clears by the next tick,
// so it is told only when it recurs; any other error is told at once. The
// bead holds the merge line either way.
func MergeHeldNotice(err error, failedBefore bool) bool {
	if errors.Is(err, ErrNetwork) || errors.Is(err, ErrHeadNotFetched) {
		return failedBefore
	}
	return true
}
