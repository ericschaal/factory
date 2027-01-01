package pipeline

import (
	"errors"
	"fmt"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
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

// MergeOutcome is what follows a request to GitHub to merge a PR.
type MergeOutcome int

const (
	MergeNoAnswer    MergeOutcome = iota // no answer from GitHub: record nothing, ask again next tick
	MergeRefused                         // record the refusal, read the branch rules again
	MergeLanded                          // close the bead out
	MergePending                         // accepted, not merged yet: record the attempt and wait
	MergeUnconfirmed                     // accepted, PR not read back: record the attempt and wait
)

// AfterMergeRequest decides what follows a request to merge a PR at head that
// ended in mergeErr, where noAnswer is whether that error is no answer from
// GitHub; pr and readErr are the PR read back after GitHub accepted the merge.
// For an outcome that is recorded it also gives the record's text: GitHub's
// refusal ("" when it accepted the merge) and the handoff.
func AfterMergeRequest(head string, mergeErr error, noAnswer bool, pr *ghtype.PR, readErr error) (outcome MergeOutcome, refused, handoff string) {
	switch {
	case mergeErr != nil && noAnswer:
		return MergeNoAnswer, "", ""
	case mergeErr != nil:
		refused = OneLine(mergeErr.Error(), 300)
		return MergeRefused, refused, "GitHub refused the merge at " + head + ": " + refused
	case readErr == nil && pr.State == ghtype.PRMerged:
		return MergeLanded, "", ""
	}
	// Accepted but not seen merged: closing out now would delete the head
	// branch, which closes the PR. A later tick sees the merge and closes the
	// bead out then.
	if readErr != nil {
		return MergeUnconfirmed, "", "GitHub accepted the merge at " + head + "; could not confirm whether the PR merged: " + OneLine(readErr.Error(), 300)
	}
	return MergePending, "", "GitHub accepted the merge at " + head + "; the PR is not merged yet"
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

// MergeHeldText returns the event detail used to suppress repeat notices,
// the notice line and the recovery instruction for an observation error.
func MergeHeldText(repo string, b *beadtype.Bead, err error) (detail, line, fix string) {
	detail = OneLine(err.Error(), 160)
	fix = "Fix the cause, or drop it: factory drop " + b.ID
	if errors.Is(err, ErrStateUnreadable) {
		fix = StateRecoveryHint(b)
	}
	line = fmt.Sprintf("It cannot be observed, so no PR in %s merges until it is fixed: %s", repo, detail)
	return detail, line, fix
}
