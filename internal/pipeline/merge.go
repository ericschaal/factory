package pipeline

import (
	"fmt"
	"time"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

// MergeDeadline is how long a merge GitHub accepted may leave the PR open
// before it is asked again: a merge queue can drop the PR and leave it open
// at the same head.
const MergeDeadline = 30 * time.Minute

// mergeTries is how many merges at one head may leave the PR open before
// the lead is asked.
const mergeTries = 2

// NextMerge decides the merge of v, the head of the merge line, with method
// at now, from the merges already asked at its PR head: the first is asked;
// one GitHub accepted is waited for until MergeDeadline after it; one that
// GitHub refused, or that is past the deadline, is asked again once; after
// that the lead is asked. A new head, or the lead's answer, starts over.
func NextMerge(v View, method string, now time.Time) Action {
	if v.PR.State == github.PRMerged {
		return PostMerge{}
	}
	head := v.PR.HeadRefOid
	m := v.State.MergesAt(head)
	switch {
	case m.Count == 0:
		return Merge{Method: method, Head: head}
	case m.Refused == "" && now.Sub(m.Last) < MergeDeadline:
		return Wait{Reason: "GitHub accepted the merge; waiting for the PR to merge"}
	case m.Count < mergeTries:
		return Merge{Method: method, Head: head}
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
