package dispatch

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// A review that finds a risk the bead was not allowed asks the lead before
// merge; Approve allows it and sends the reviewed head to the merge line
// with no second review.
func TestE2EReviewNewRiskApproved(t *testing.T) {
	h := newHarness(t, 1, true)
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		rev := approve(in)
		rev.Risks = []string{"design"}
		return rev
	}
	id := h.bead("Add a", "a.txt", "a\n")
	h.until("waiting on the lead", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	s, _, err := pipeline.LoadState(h.show(id))
	if err != nil || s.Question == nil || !strings.Contains(s.Question.Ask, "restructures code") {
		t.Fatalf("question %+v (%v)", s.Question, err)
	}
	if _, _, err := Choose(h.ctx, h.r, id, s.QuestionID(), "A"); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); !b.Has("risk:design") || b.Stage() != beads.StageMerge {
		t.Fatalf("after Approve: %s %v", b.Status, b.Labels)
	}
	h.until("merged", 30, h.closed(id))
	if n := count(h.records(id), func(r runrec.Doc) bool { return r.Skill == runrec.SkillReview }); n != 1 {
		t.Errorf("%d reviews, want 1", n)
	}
}

// A review that finds a risk the bead's goal asks for, in the words of the
// stored brief, sends the PR to the merge line without asking the lead, and
// the review on the PR shows the goal and its words.
func TestE2EReviewCoveredRiskMerges(t *testing.T) {
	h := newHarness(t, 1, true)
	brief := `{"purpose":"p","goals":[{"id":"sound-code","goal":"Restructure code that fights its model.","done":"No workaround is left."}]}`
	if _, err := SaveBrief(h.ctx, h.r, []byte(brief)); err != nil {
		t.Fatal(err)
	}
	var goal *contract.Goal
	h.verdict = func(in contract.ReviewInput, _ agent.Spec) contract.Review {
		goal = in.Goal
		rev := approve(in)
		rev.Risks = []string{"design"}
		rev.Covered = contract.CoveredRisks{{Risk: "design", Quote: "restructure code that fights its model"}}
		return rev
	}
	id := h.bead("Add a", "a.txt", "a\n")
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.GoalPrefix + "sound-code"}}); err != nil {
		t.Fatal(err)
	}
	h.until("merged", 30, h.closed(id))
	if goal == nil || goal.ID != "sound-code" {
		t.Errorf("the review's goal: %+v", goal)
	}
	if b := h.show(id); b.Has(beads.NeedsHuman) {
		t.Errorf("a covered risk asked the lead: %v", b.Labels)
	}
	var rr *contract.ReviewRecord
	for _, r := range h.records(id) {
		if r.Review != nil {
			rr = r.Review
		}
	}
	if rr == nil || len(rr.NewRisks) != 0 || len(rr.Covered) != 1 || rr.Covered[0].Goal != "sound-code" {
		t.Errorf("review record %+v, want design covered by sound-code and no new risk", rr)
	}
}
