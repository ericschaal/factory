package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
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
	// LastReviewed is the head of the latest review, "" before the first.
	LastReviewed string
	// Earlier are the latest review's open items, with their numbers.
	Earlier []contract.Item
	// EarlierText is the latest review's list when an older text record
	// holds it, with no typed items.
	EarlierText string
	// NextItem numbers the next new item, so numbers are never reused.
	NextItem int
}

// Reviews reads a PR's review history from the bead's run records.
func Reviews(h *runrec.History, prURL string) ReviewHistory {
	rh := ReviewHistory{Round: 1, NextItem: 1}
	var latest *runrec.Record
	for _, r := range h.Records {
		if r == nil || r.Skill() != runrec.SkillReview || r.PR() != prURL || r.Verdict() == "none" || r.Verdict() == "" {
			continue
		}
		latest = r
		if r.Verdict() == "changes" {
			rh.Round++
		}
		if r.Review != nil {
			for _, it := range r.Review.Items {
				if it.N >= rh.NextItem {
					rh.NextItem = it.N + 1
				}
			}
		}
	}
	if latest != nil {
		rh.LastReviewed = latest.Head()
		if latest.Review != nil {
			rh.Earlier = latest.Review.Items
		} else if latest.Verdict() == "changes" {
			rh.EarlierText = latest.Handoff()
		}
	}
	return rh
}

// reviewFollowups are a review record's follow-ups, typed or from an older
// text record.
func reviewFollowups(r *runrec.Record) []contract.Followup {
	if r.Review != nil {
		return r.Review.Followups
	}
	var out []contract.Followup
	for _, f := range r.Followups {
		p := 2
		fmt.Sscanf(strings.TrimPrefix(strings.ToUpper(f.Priority), "P"), "%d", &p)
		out = append(out, contract.Followup{Title: f.Title, Type: f.Type, Priority: p, Why: f.Why})
	}
	return out
}

// MergeFollowups are the beads to file for the latest merge review's
// follow-ups: a bug open, anything else deferred as a task until the lead or
// a planning pass promotes it. Only a merge verdict names follow-ups, judged
// once at the final head.
func MergeFollowups(h *runrec.History, beadID, prURL string) []beads.Spec {
	r := h.Latest(func(x *runrec.Record) bool { return x.Skill() == runrec.SkillReview && x.Verdict() == "merge" })
	if r == nil {
		return nil
	}
	var out []beads.Spec
	for _, f := range reviewFollowups(r) {
		s := beads.Spec{Title: f.Title, Type: "bug", Priority: f.Priority,
			Description: f.Why + "\n\nFollow-up from the review of " + prURL + ".", Deps: []string{"discovered-from:" + beadID}}
		if !f.Bug() {
			s.Type, s.Status = "task", "deferred"
		}
		out = append(out, s)
	}
	return out
}

// LeadAnswer is what the lead wrote since the last record a skill run wrote:
// plain comments, not run records.
func LeadAnswer(h *runrec.History) string {
	start := 0
	for i := len(h.Records) - 1; i >= 0; i-- {
		if r := h.Records[i]; r != nil && r.Skill() != runrec.SkillDispatch {
			start = i + 1
			break
		}
	}
	var out []string
	for i := start; i < len(h.Comments); i++ {
		if h.Records[i] == nil {
			out = append(out, strings.TrimSpace(h.Comments[i].Text))
		}
	}
	return strings.Join(out, "\n\n")
}

// DecideReview turns a checked review into the record to keep and what
// happens to the bead. Open earlier items keep their numbers; new items take
// the next ones. A changes verdict in the last allowed round goes to the lead
// instead.
func DecideReview(in contract.ReviewInput, r contract.Review) (contract.ReviewRecord, Action) {
	rr := contract.ReviewRecord{Verdict: r.Verdict, Round: in.Round, Criteria: r.Criteria, Earlier: r.Earlier,
		Followups: r.Followups, Question: r.Question, Notes: r.Notes}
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
	case "merge":
		return rr, Move{From: beads.StageReview, To: beads.StageMerge}
	case "changes":
		// After the lead answered (often this very escalation), the items go
		// to the author instead of back to the lead.
		if in.Round < in.MaxRounds || strings.TrimSpace(in.Answer) != "" {
			return rr, Move{From: beads.StageReview, To: beads.StageChanges}
		}
		rr.Verdict = "escalate"
		rr.Question = &contract.Question{
			Ask: fmt.Sprintf("Review round %d of %d still has open items. How should this PR go on?", in.Round, in.MaxRounds),
			Options: []contract.Option{
				{Choice: "Another round", Consequence: "answer with guidance; the author works through the listed items, and the next review comes back to you if items stay open."},
				{Choice: "Take it over", Consequence: "fix or close the PR by hand, then move the bead on."},
			},
			Pick: "A", Why: "the open items are listed and each is fixable in this PR.",
		}
	}
	return rr, Escalate{Mode: "review", Question: rr.Question, Handoff: rr.Handoff()}
}
