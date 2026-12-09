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
