package runrec

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/contract"
)

const review = `factory-run v1
run: manual-20261201T170500Z
skill: review-pr
mode: review
model: opus
session: unknown
started: 2026-12-01T17:05:00Z
ended: 2026-12-01T17:20:00Z
outcome: stage:merge
pr: https://github.com/o/r/pull/7
head: 0123456789abcdef0123456789abcdef01234567
handoff: all criteria met
  second line
verdict: merge
round: 1
followups:
- Cache the token | task | 3 | saves a call per request
- Rename helper | chore | 4 | clearer`

func TestParse(t *testing.T) {
	r, ok := Parse(review)
	if !ok || r.Verdict() != "merge" || r.Head() != "0123456789abcdef0123456789abcdef01234567" || r.Get("round") != "1" {
		t.Fatalf("%+v", r.Fields)
	}
	if r.Handoff() != "all criteria met\nsecond line" {
		t.Errorf("handoff %q", r.Handoff())
	}
	if len(r.Followups) != 2 || r.Followups[0].Title != "Cache the token" || r.Followups[1].Priority != "4" {
		t.Errorf("%+v", r.Followups)
	}
	if _, ok := Parse("just a comment"); ok {
		t.Error("plain comment parsed as a record")
	}
}

func TestQuestionBlock(t *testing.T) {
	r, _ := Parse("factory-run v1\nrun: x\nskill: implement-bead\noutcome: needs-human\nquestion: Reject on load?\noptions:\n  A) Reject on load: fail fast.\n  B) Reject on connect: later.\npick: A, because strict.")
	if !strings.Contains(r.Question, "B) Reject on connect") || r.Get("pick") != "A, because strict." {
		t.Fatalf("%q %+v", r.Question, r.Fields)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	now := time.Now()
	w := Write{Run: "factory-1", Mode: ModeCrash, Outcome: ModeCrash, Started: now, Ended: now, Handoff: "line one\nline two",
		Question: &contract.Question{Ask: "Retry?", Options: []contract.Option{{Choice: "yes", Consequence: "again"}, {Choice: "no", Consequence: "stop"}}, Pick: "A", Why: "cheap"},
		Rerun:    &Rerun{Kind: "infra", Checks: []string{"test"}}}
	r, ok := Parse(w.String())
	if !ok || !r.Failure() || r.PR() != "" || r.Handoff() != "line one\nline two" || !strings.Contains(r.Question, "B) no: stop") ||
		r.Rerun.Kind != "infra" || r.Skill() != SkillDispatch || !r.V2() {
		t.Fatalf("%+v %q", r.Fields, r.Question)
	}
}

func TestWriteReview(t *testing.T) {
	rr := &contract.ReviewRecord{Verdict: "changes", Round: 2, Items: []contract.Item{{N: 3, Change: contract.Change{Kind: "bug", Problem: "p", Fix: "f"}}},
		Followups: []contract.Followup{{Title: "Later", Type: "task", Priority: 3, Why: "w"}}}
	w := Write{Run: "factory-2", Skill: SkillReview, Mode: "review", PR: "https://github.com/o/r/pull/7", Head: "abc", Review: rr}
	r, ok := Parse(w.String())
	if !ok || r.Skill() != SkillReview || r.Verdict() != "changes" || r.Get("round") != "2" || r.Review.Items[0].N != 3 || r.Review.Followups[0].Title != "Later" {
		t.Fatalf("%+v %+v", r.Fields, r.Review)
	}
}

func TestRecentFailures(t *testing.T) {
	crash := Write{Run: "factory-1", Mode: ModeCrash, Outcome: ModeCrash}.String()
	c := func(author, text string) Comment { return Comment{Author: author, Text: text} }
	for _, tc := range []struct {
		name string
		cs   []Comment
		want int
	}{
		{"two crashes", []Comment{c("factory-1", crash), c("factory-2", crash)}, 2},
		{"lead's answer resets", []Comment{c("factory-1", crash), c("Eric", "Retry."), c("factory-2", crash)}, 1},
		{"garbled run record does not reset", []Comment{c("factory-1", crash), c("factory-2", "factory-run v2\n{not json"), c("factory-2", crash)}, 2},
		{"plain comment from a run does not reset", []Comment{c("factory-1", crash), c("factory-2", "done, I think"), c("factory-dispatcher", crash)}, 2},
	} {
		if got := NewHistory(tc.cs).RecentFailures(); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestSinceLead(t *testing.T) {
	crash := Write{Run: "factory-1", Mode: ModeCrash, Outcome: ModeCrash}.String()
	c := func(author, text string) Comment { return Comment{Author: author, Text: text} }
	for _, tc := range []struct {
		name string
		cs   []Comment
		want int
	}{
		{"no lead comment: all", []Comment{c("factory-1", crash), c("factory-2", crash)}, 2},
		{"after the latest lead comment", []Comment{c("factory-1", crash), c("Eric", "A"), c("factory-2", crash), c("Eric", "B"), c("factory-3", crash)}, 1},
		{"lead comment last: none", []Comment{c("factory-1", crash), c("Eric", "Retry.")}, 0},
		{"a run's plain comment is not the lead's", []Comment{c("factory-1", crash), c("factory-2", "done, I think"), c("factory-3", crash)}, 3},
	} {
		if got := len(NewHistory(tc.cs).SinceLead().Records); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
	var h *History
	if h.SinceLead() != nil {
		t.Error("nil history")
	}
}
