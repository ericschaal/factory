package contract

import (
	"strings"
	"testing"
	"time"
)

// Both briefs list the lead's answers oldest first with their times and
// say the newest wins; the single Answer of the last escalation still
// renders as before.
func TestBriefLeadAnswers(t *testing.T) {
	answers := []LeadAnswer{
		{At: time.Date(2026, 12, 1, 12, 17, 0, 0, time.UTC), Text: "Go with A: drop criterion 1.", Question: "I'll drop the lookups. OK?"},
		{At: time.Date(2026, 12, 1, 12, 49, 0, 0, time.UTC), Text: "Keep criterion 1 after all.\nSend it back."},
	}
	want := "\n## The lead's answers\n\n"
	items := []string{
		"\n1. 2026-12-01 12:17 UTC, to: I'll drop the lookups. OK?\n\n   Go with A: drop criterion 1.\n",
		"\n2. 2026-12-01 12:49 UTC\n\n   Keep criterion 1 after all.\n   Send it back.\n",
	}
	briefs := map[string]func([]LeadAnswer, string) string{
		"implement": func(as []LeadAnswer, a string) string {
			in := implementInput(ModeNew)
			in.Answers, in.Answer = as, a
			return in.Brief()
		},
		"review": func(as []LeadAnswer, a string) string {
			in := input(1)
			in.Answers, in.Answer = as, a
			return in.Brief()
		},
	}
	for name, brief := range briefs {
		t.Run(name, func(t *testing.T) {
			b := brief(answers, "")
			at := strings.Index(b, want)
			if at < 0 {
				t.Fatalf("no answers section:\n%s", b)
			}
			first, second := strings.Index(b, items[0]), strings.Index(b, items[1])
			if first < at || second < first {
				t.Errorf("the answers are not listed oldest first with their times:\n%s", b)
			}
			if !strings.Contains(b, "the newest wins") || !strings.Contains(b, "never ask the lead which one stands") {
				t.Errorf("the brief does not say the newest answer wins:\n%s", b)
			}
			if b := brief(nil, ""); strings.Contains(b, "The lead's answer") {
				t.Errorf("no answers, but a section:\n%s", b)
			}
			if b := brief(nil, "Go with A."); !strings.Contains(b, "\n## The lead's answer\n\n") || !strings.Contains(b, "Go with A.\n") || strings.Contains(b, want) {
				t.Errorf("the last escalation's answer does not render as before:\n%s", b)
			}
		})
	}
}

// A merge needs criteria to check, or the lead's word: an answer in the
// history counts as much as the last escalation's.
func TestReviewMergeWithoutCriteriaNeedsAnAnswer(t *testing.T) {
	in := input(1)
	in.Criteria = nil
	r := Review{Verdict: VerdictMerge}
	var errs []string
	r.checkVerdict(in, &errs)
	if len(errs) == 0 {
		t.Fatal("a merge with no criteria and no answer passed")
	}
	in.Answers = []LeadAnswer{{Text: "Ship it as it is."}}
	errs = nil
	r.checkVerdict(in, &errs)
	if len(errs) != 0 {
		t.Errorf("a merge with the lead's answer was refused: %v", errs)
	}
}
