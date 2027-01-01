package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

// ReviewHistory is what earlier reviews of a PR tell the next one.
type ReviewHistory struct {
	// Round is the number of earlier changes verdicts on the PR, plus one.
	// Reviews that ended in merge or escalate (a re-review after a conflict
	// fix, an update or an answer) do not spend a round.
	Round int
	// MaxRounds is the last round before the lead hears of open items: the
	// budget, counted from the lead's latest answer.
	MaxRounds int
	// LastReviewed is the head of the latest review, "" before the first.
	LastReviewed string
	// Earlier are the latest review's open items, with their numbers.
	Earlier []contract.Item
	// NextItem numbers the next new item, so numbers are never reused.
	NextItem int
}

// Reviews is what the earlier reviews of prURL tell the next run, with a
// budget of budget rounds.
func Reviews(s State, prURL string, budget int) ReviewHistory {
	r := s.ReviewOf(prURL)
	return ReviewHistory{Round: r.Changes + 1, MaxRounds: r.Answered + budget, LastReviewed: r.Head, Earlier: r.Items, NextItem: r.LastItem + 1}
}

// ReviewCriteria returns the criteria to check and whether they came from the PR.
func ReviewCriteria(beadCriteria, prBody string) ([]contract.Criterion, bool) {
	if criteria := contract.ParseCriteria(beadCriteria); len(criteria) > 0 {
		return criteria, false
	}
	derived := contract.ParseCriteria(contract.Section(prBody, contract.DerivedCriteriaTitle))
	return derived, len(derived) > 0
}

// ReviewCheckNames names the checks that gate the review: the required ones,
// or every check on the PR when none is required.
func ReviewCheckNames(checks []ghtype.Check, required []string) []string {
	if len(required) > 0 {
		return required
	}
	var out []string
	for _, c := range checks {
		if !slices.Contains(out, c.Label()) {
			out = append(out, c.Label())
		}
	}
	return out
}

// DecideReview turns a checked review into the record to keep and what
// happens to the bead. Open earlier items keep their numbers; new items take
// the next ones. A changes verdict in the last allowed round goes to the lead
// instead.
func DecideReview(in contract.ReviewInput, r contract.Review) (contract.ReviewRecord, Action) {
	rr := contract.ReviewRecord{Verdict: r.Verdict, Round: in.Round, Criteria: r.Criteria, Earlier: r.Earlier,
		Question: r.Question, Notes: r.Notes, Risks: r.Risks}
	if in.Goal != nil {
		rr.Covered = contract.Recorded(in.Goal.ID, r.Covered)
	}
	earlier := map[int]contract.Item{}
	for _, it := range in.Earlier {
		earlier[it.N] = it
	}
	for _, e := range r.Earlier {
		if !e.Fixed {
			rr.Items = append(rr.Items, earlier[e.N])
		}
	}
	n := in.NextItem
	for _, c := range r.Changes {
		rr.Items = append(rr.Items, contract.Item{N: n, Change: c})
		n++
	}
	switch r.Verdict {
	case contract.VerdictMerge:
		allowed := Allowed(in, r.Covered)
		for _, risk := range r.Risks {
			if !slices.Contains(allowed, risk) && !slices.Contains(rr.NewRisks, risk) {
				rr.NewRisks = append(rr.NewRisks, risk)
			}
		}
		if len(rr.NewRisks) == 0 {
			return rr, Move{From: beadtype.StageReview, To: beadtype.StageMerge}
		}
		// The verdict stays merge, approving this head: Approve sends the
		// bead to the merge line with no second review.
		rr.Question = RiskQuestion(rr.NewRisks)
	case contract.VerdictChanges:
		// After the lead answered (often this very escalation), the items go
		// to the author instead of back to the lead.
		if in.Round < in.MaxRounds || strings.TrimSpace(in.Answer) != "" {
			return rr, Move{From: beadtype.StageReview, To: beadtype.StageChanges}
		}
		// The verdict stays changes, spending the round, and Another round
		// sends the items straight to the author: a review of the same head
		// after the answer would only repeat them.
		rr.Question = &contract.Question{
			Proposal: "I'll give the author one more round on the open review items, since each one can be fixed in this pull request.",
			Ask:      fmt.Sprintf("Review round %d of %d still has open items.", in.Round, in.MaxRounds),
			Options: []contract.Option{
				{Choice: "Another round", Consequence: "the author works through the listed items, with a fresh round budget before you hear of open items again.", To: beadtype.StageChanges},
				{Choice: "Take it over", Consequence: "fix or close the PR by hand, then move the bead on.", Lead: contract.LeadTakes},
			},
			Pick: "A", Why: "the open items are listed and each is fixable in this PR.",
		}
	}
	return rr, Escalate{Mode: contract.ModeReview, Question: rr.Question, Handoff: rr.Handoff()}
}

// Allowed are the risks a change to in's bead may carry without asking the
// lead: those the lead allowed, and those of covered that the goal the bead
// serves says in the words quoted.
func Allowed(in contract.ReviewInput, covered []contract.Covered) []string {
	out := slices.Clone(in.Allowed)
	for _, c := range covered {
		if in.Goal != nil && in.Goal.Says(c.Quote) {
			out = append(out, string(c.Risk))
		}
	}
	return out
}

// RiskQuestion asks the lead to allow risks, names from beadtype.Risks, that
// the reviewer found in a change the bead was not allowed: Approve allows
// them all and sends the approved head to the merge line, Deny drops the
// bead and closes its PR.
func RiskQuestion(risks []string) *contract.Question {
	var words, labels []string
	for _, r := range beadtype.Risks {
		if slices.Contains(risks, r.Name) {
			words, labels = append(words, r.Words), append(labels, beadtype.RiskLabel(r.Name))
		}
	}
	return &contract.Question{
		Proposal: "I'll merge this reviewed change if you accept that it " + strings.Join(words, "; and that it ") + ".",
		Ask:      "The change " + strings.Join(words, "; ") + ", and the bead was not queued to.",
		Options: []contract.Option{
			{Choice: "Approve", Consequence: "the bead is allowed these risks, and the PR goes to the merge line as reviewed.", Grants: labels, To: beadtype.StageMerge},
			{Choice: "Deny", Consequence: "the PR is closed and the bead dropped.", Then: contract.ThenClose},
		},
		Pick: "A",
		Why:  "the review found nothing else to change.",
	}
}

// ReReviewFrom is the commit a re-review's built-in review starts from: none
// when the PR has not changed since the last reviewed head, so there is
// nothing new for it; that head when the PR still builds on it and has
// merged nothing from its base since; else prBase, the PR's base, so that a
// force-push or a merge from the base, whose changes are not the PR's, has
// the whole PR reviewed. The built-in takes a commit, never the tree the
// re-review's own diff starts from.
func ReReviewFrom(reviewed, prBase string, changed, ancestor, mergedBase bool) string {
	switch {
	case !changed:
		return ""
	case !ancestor || mergedBase:
		return prBase
	}
	return reviewed
}

// reviewDetailLimit caps a review.verdict event's detail so board history and
// logs stay on one short line while leaving room beyond retroNoteLimit.
const reviewDetailLimit = 300

// ReviewVerdictDetail is the one-line detail for an events.ReviewVerdict
// event. Merge and escalate verdicts name only the verdict and round; a
// changes verdict adds every open item's kind before the items' problems so
// the kinds survive both this cut and the retro's note clip.
func ReviewVerdictDetail(rr contract.ReviewRecord) string {
	base := fmt.Sprintf("%s (round %d)", rr.Verdict, rr.Round)
	if rr.Verdict != contract.VerdictChanges || len(rr.Items) == 0 {
		return base
	}
	var kinds, problems []string
	for _, it := range rr.Items {
		if k := strings.TrimSpace(it.Kind); k != "" && !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
		if p := strings.TrimSpace(it.Problem); p != "" {
			problems = append(problems, p)
		}
	}
	switch {
	case len(kinds) > 0 && len(problems) > 0:
		return OneLine(fmt.Sprintf("%s: %s — %s", base, strings.Join(kinds, ", "), strings.Join(problems, "; ")), reviewDetailLimit)
	case len(kinds) > 0:
		return OneLine(fmt.Sprintf("%s: %s", base, strings.Join(kinds, ", ")), reviewDetailLimit)
	case len(problems) > 0:
		return OneLine(fmt.Sprintf("%s: %s", base, strings.Join(problems, "; ")), reviewDetailLimit)
	default:
		return base
	}
}
