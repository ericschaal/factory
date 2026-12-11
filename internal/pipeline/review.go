package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// MaxRepairs is how many times a run whose result was rejected is resumed,
// in the same session, with the errors to fix. After that the run counts as
// failed (retried once, then escalated, like a crash).
const MaxRepairs = 3

// RepairPrompt is what a rejected run is resumed with.
func RepairPrompt(err error) string {
	if err == nil {
		return "You ended without returning a result. Return the complete result now with the StructuredOutput tool."
	}
	return "Your result was rejected. Fix every error below and return the complete result again with the StructuredOutput tool. Change only what the errors need.\n\n" + err.Error()
}

// ReviewHistory is what earlier reviews of a PR tell the next one.
type ReviewHistory struct {
	// Round is the number of earlier changes verdicts on the PR, plus one.
	// Reviews that ended in merge or escalate (a re-review after a conflict
	// fix, an update or an answer) do not spend a round.
	Round int
	// MaxRounds is the round from which the lead hears of open items unless
	// the round fixed an earlier one: the budget, counted from the lead's
	// latest answer.
	MaxRounds int
	// LastRound is the hard cap: from it on the lead hears of open items
	// even when the latest round fixed some. Twice the budget, counted from
	// the lead's latest answer.
	LastRound int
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
	return ReviewHistory{Round: r.Changes + 1, MaxRounds: r.Answered + budget, LastRound: r.Answered + 2*budget, LastReviewed: r.Head, Earlier: r.Items, NextItem: r.LastItem + 1}
}

// ToFile is a bead to file, and the merge it escaped from (see Trace), or
// nil.
type ToFile struct {
	Spec   beadtype.Spec
	Escape *Merged
}

// MergeFollowups are the beads to file for the latest merge review's
// follow-ups: a bug open, anything else deferred as a task until the lead or
// a planning pass promotes it, each bug traced through ms. Only a merge
// verdict names follow-ups, judged once at the final head.
func MergeFollowups(s State, beadID, prURL string, ms []Merged) []ToFile {
	var out []ToFile
	for _, f := range s.Followups {
		sp := beadtype.Spec{Title: f.Title, Type: "bug", Priority: f.Priority,
			Description: f.Why + "\n\nFollow-up from the review of " + prURL + ".", Deps: []string{"discovered-from:" + beadID}}
		if !f.Bug() {
			sp.Type, sp.Status = "task", beadtype.StatusDeferred
		}
		m := Trace(&sp, f.Commit, ms)
		out = append(out, ToFile{Spec: sp, Escape: m})
	}
	return out
}

// DecideReview turns a checked review into the record to keep and what
// happens to the bead. Open earlier items keep their numbers; new items take
// the next ones. A changes verdict in the last allowed round goes to the lead
// instead.
func DecideReview(in contract.ReviewInput, r contract.Review) (contract.ReviewRecord, Action) {
	rr := contract.ReviewRecord{Verdict: r.Verdict, Round: in.Round, Criteria: r.Criteria, Earlier: r.Earlier,
		Followups: r.Followups, Question: r.Question, Notes: r.Notes, Risks: r.Risks}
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
		// Past the budget, a round that fixed an item still makes progress.
		ask := fmt.Sprintf("Review round %d reached the cap of %d rounds and still has open items.", in.Round, in.LastRound)
		if in.Round < in.LastRound {
			if slices.ContainsFunc(r.Earlier, func(e contract.EarlierCheck) bool { return e.Fixed }) {
				return rr, Move{From: beadtype.StageReview, To: beadtype.StageChanges}
			}
			ask = fmt.Sprintf("Review round %d fixed none of the earlier items and still has open items.", in.Round)
		}
		rr.Verdict = contract.VerdictEscalate
		rr.Question = &contract.Question{
			Proposal: "I'll give the author one more round on the open review items, since each one can be fixed in this pull request.",
			Ask:      ask,
			Options: []contract.Option{
				{Choice: "Another round", Consequence: "the author works through the listed items, with a fresh round budget before you hear of open items again."},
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
		Proposal: "I'll merge it as it is: the review found it ready.",
		Ask:      "The change " + strings.Join(words, "; ") + ", and the bead was not queued to.",
		Options: []contract.Option{
			{Choice: "Approve", Consequence: "the bead is allowed these risks, and the PR goes to the merge line as reviewed.", Grants: labels, To: beadtype.StageMerge},
			{Choice: "Deny", Consequence: "the PR is closed and the bead dropped.", Then: contract.ThenClose},
		},
		Pick: "A",
		Why:  "the review found nothing else to change.",
	}
}
