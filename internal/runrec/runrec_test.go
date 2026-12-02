package runrec

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/contract"
)

func TestParse(t *testing.T) {
	if _, ok := Parse("just a comment"); ok {
		t.Error("plain comment parsed as a record")
	}
	if _, ok := Parse("factory-run v1\nrun: x\nskill: review-pr\nverdict: merge"); ok {
		t.Error("a v1 text record is no longer read")
	}
	if _, ok := Parse(HeaderV2 + "\n{not json"); ok {
		t.Error("a garbled record parsed")
	}
	if r, ok := Parse("```\n" + Write{Run: "x"}.String()); !ok || r.Run != "x" {
		t.Errorf("fenced record: %+v", r)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	now := time.Now()
	w := Write{Run: "factory-1", Mode: ModeCrash, Outcome: ModeCrash, Started: now, Ended: now, Handoff: "line one\nline two",
		Question: &contract.Question{Ask: "Retry?", Options: []contract.Option{{Choice: "yes", Consequence: "again"}, {Choice: "no", Consequence: "stop"}}, Pick: "A", Why: "cheap"},
		Rerun:    &Rerun{Kind: "infra", Checks: []string{"test"}}}
	r, ok := Parse(w.String())
	if !ok || r.PR != "" || r.Handoff != "line one\nline two" || r.Ask() != "Retry?" || !strings.Contains(r.Question.Text(), "B) no: stop") ||
		r.Rerun.Kind != "infra" || r.Skill != SkillDispatch {
		t.Fatalf("%+v", r)
	}
}

func TestWriteReview(t *testing.T) {
	rr := &contract.ReviewRecord{Verdict: "changes", Round: 2, Items: []contract.Item{{N: 3, Change: contract.Change{Kind: "bug", Problem: "p", Fix: "f"}}},
		Followups: []contract.Followup{{Title: "Later", Type: "task", Priority: 3, Why: "w"}}}
	w := Write{Run: "factory-2", Skill: SkillReview, Mode: "review", PR: "https://github.com/o/r/pull/7", Head: "abc", Review: rr}
	r, ok := Parse(w.String())
	if !ok || r.Skill != SkillReview || r.Verdict() != "changes" || r.Review.Round != 2 || r.Review.Items[0].N != 3 || r.Review.Followups[0].Title != "Later" {
		t.Fatalf("%+v %+v", r, r.Review)
	}
}

func TestHistory(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h := NewHistory([]Comment{{Author: "factory-1", Text: Write{Run: "factory-1"}.String(), Created: at}, {Author: "eric", Text: "Go."}})
	if h.Records[1] != nil || h.Records[0].Author != "factory-1" || !h.Records[0].Created.Equal(at) {
		t.Fatalf("%+v", h.Records)
	}
	if r := h.Latest(func(r *Record) bool { return r.Run == "factory-1" }); r == nil {
		t.Error("latest")
	}
}
