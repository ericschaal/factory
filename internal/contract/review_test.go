package contract

import (
	"strings"
	"testing"
)

func input(round int) ReviewInput {
	in := ReviewInput{
		Criteria: []Criterion{{1, "a"}, {2, "b"}},
		PR:       PR{Head: "abc"},
		Round:    round, MaxRounds: 3, LastRound: 6, NextItem: 4,
	}
	if round > 1 {
		in = anchored(in)
		in.Earlier = []Item{{N: 3, Change: Change{Kind: "bug", File: "old.go", Problem: "p", Fix: "f"}}}
	}
	return in
}

// anchored makes in a re-review: it follows the review of head def, and the
// PR changed only new.go since.
func anchored(in ReviewInput) ReviewInput {
	in.LastReviewed = "def"
	in.ChangedSince = []string{"new.go"}
	return in
}

// lost drops the last reviewed head, as the dispatcher does when it is no
// longer in git; every file of the PR then counts as changed since.
func lost(in ReviewInput) ReviewInput {
	in.LastReviewed = ""
	in.ChangedSince = []string{"old.go", "new.go"}
	return in
}

func merge(in ReviewInput) Review {
	r := Review{Verdict: "merge"}
	for _, c := range in.Criteria {
		r.Criteria = append(r.Criteria, CriterionCheck{N: c.N, Met: true, Evidence: "e"})
	}
	for _, e := range in.Earlier {
		r.Earlier = append(r.Earlier, EarlierCheck{N: e.N, Fixed: true, Note: "n"})
	}
	return r
}

func TestReviewCheck(t *testing.T) {
	exists := func(f string) bool { return f == "new.go" || f == "old.go" }
	q := &Question{Ask: "?", Options: []Option{{Choice: "x", Consequence: "y"}, {Choice: "z", Consequence: "w"}}, Pick: "B", Why: "w"}
	cases := []struct {
		name string
		in   ReviewInput
		edit func(*Review)
		want string // "" for valid
	}{
		{"merge", input(1), func(*Review) {}, ""},
		{"merge round 2", input(2), func(*Review) {}, ""},
		{"criterion missing", input(1), func(r *Review) { r.Criteria = r.Criteria[:1] }, "criterion 2 is not answered"},
		{"criterion twice", input(1), func(r *Review) { r.Criteria = append(r.Criteria, r.Criteria[0]) }, "criterion 1 is answered more than once"},
		{"unknown criterion", input(1), func(r *Review) { r.Criteria[0].N = 9 }, "no criterion 9"},
		{"earlier not answered", input(2), func(r *Review) { r.Earlier = nil }, "earlier item 3 is not answered"},
		{"merge with unmet", input(1), func(r *Review) { r.Criteria[0].Met = false }, "merge with an unmet criterion"},
		{"merge with open earlier", input(2), func(r *Review) { r.Earlier[0].Fixed = false }, "earlier item still open"},
		{"merge with changes", input(1), func(r *Review) {
			r.Changes = []Change{{Kind: "bug", File: "new.go", Problem: "p", Fix: "f"}}
		}, "merge with changes listed"},
		{"changes with nothing open", input(1), func(r *Review) { r.Verdict = "changes" }, "use merge"},
		{"changes with open earlier only", input(2), func(r *Review) { r.Verdict = "changes"; r.Earlier[0].Fixed = false }, ""},
		{"escalate without question", input(1), func(r *Review) { r.Verdict = "escalate" }, "give a question"},
		{"question without escalate", input(1), func(r *Review) { r.Question = q }, "give a question"},
		{"escalate", input(1), func(r *Review) { r.Verdict = "escalate"; r.Question = q }, ""},
		{"escalate with then close", input(1), func(r *Review) {
			r.Verdict = "escalate"
			r.Question = &Question{Ask: "?", Options: []Option{{Choice: "x", Consequence: "y"}, {Choice: "Close", Consequence: "w", Then: ThenClose}}, Pick: "A", Why: "w"}
		}, "only the planner's questions and implement escalations close a bead"},
		{"escalate with then park", input(1), func(r *Review) {
			r.Verdict = "escalate"
			r.Question = &Question{Ask: "?", Options: []Option{{Choice: "x", Consequence: "y"}, {Choice: "Park", Consequence: "w", Then: ThenPark}}, Pick: "A", Why: "w"}
		}, "only the planner's questions park a bead"},
		{"pick out of range", input(1), func(r *Review) {
			r.Verdict = "escalate"
			r.Question = &Question{Ask: "?", Options: q.Options, Pick: "C", Why: "w"}
		}, "C is not one of the 2 options"},
		{"file does not exist", input(1), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "bug", File: "/abs/gone.go", Problem: "p", Fix: "f"}}
		}, "does not exist at the reviewed head"},
		{"line without file", input(1), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "rules", Line: 3, Problem: "p", Fix: "f"}}
		}, "a line needs a file"},
		{"round 2 structure on old code", input(2), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "structure", File: "old.go", Problem: "p", Fix: "f"}}
		}, "has not changed since the last reviewed head"},
		{"round 2 bug on old code", input(2), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "bug", File: "old.go", Problem: "p", Fix: "f"}}
		}, ""},
		{"round 2 structure on new code", input(2), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "structure", File: "new.go", Line: 4, Problem: "p", Fix: "f"}}
		}, ""},
		{"round 1 structure anywhere", input(1), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "structure", File: "old.go", Problem: "p", Fix: "f"}}
		}, ""},
		{"re-review in round 1 structure on old code", anchored(input(1)), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "structure", File: "old.go", Problem: "p", Fix: "f"}}
		}, "has not changed since the last reviewed head"},
		{"re-review in round 1 bug and criterion on old code", anchored(input(1)), func(r *Review) {
			r.Verdict = "changes"
			r.Criteria[0].Met = false
			r.Changes = []Change{
				{Kind: "bug", File: "old.go", Problem: "p", Fix: "f"},
				{Kind: "criterion", File: "old.go", Problem: "p", Fix: "f"},
			}
		}, ""},
		{"re-review in round 1 structure on new code", anchored(input(1)), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "structure", File: "new.go", Problem: "p", Fix: "f"}}
		}, ""},
		{"duplicate follow-up", input(1), func(r *Review) {
			r.Followups = []Followup{{Title: "X", Type: "improvement", Priority: 2, Why: "w"}, {Title: "x ", Type: "bug", Priority: 1, Why: "w"}}
		}, "listed twice"},
		{"follow-ups only on merge", input(1), func(r *Review) {
			r.Verdict = "changes"
			r.Changes = []Change{{Kind: "tests", File: "new.go", Problem: "p", Fix: "f"}}
			r.Followups = []Followup{{Title: "X", Type: "bug", Priority: 2, Why: "w"}}
		}, "only a merge verdict names follow-ups"},
		{"too many improvements", input(1), func(r *Review) {
			for _, t := range []string{"A", "B", "C"} {
				r.Followups = append(r.Followups, Followup{Title: t, Type: "improvement", Priority: 3, Why: "w"})
			}
		}, "3 improvements; name at most 2"},
		{"bugs are not limited", input(1), func(r *Review) {
			for _, t := range []string{"A", "B", "C", "D"} {
				r.Followups = append(r.Followups, Followup{Title: t, Type: "bug", Priority: 3, Why: "w"})
			}
			r.Followups = append(r.Followups, Followup{Title: "E", Type: "improvement", Priority: 3, Why: "w"}, Followup{Title: "F", Type: "improvement", Priority: 4, Why: "w"})
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := merge(c.in)
			c.edit(&r)
			err := r.Check(c.in, exists)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestReviewNoCriteriaMustEscalate(t *testing.T) {
	in := input(1)
	in.Criteria = nil
	if err := (Review{Verdict: "merge"}).Check(in, func(string) bool { return true }); err == nil || !strings.Contains(err.Error(), "escalate") {
		t.Fatalf("merge with no criteria: %v", err)
	}
	in.Answer = "No criteria needed: merge it."
	if err := (Review{Verdict: "merge"}).Check(in, func(string) bool { return true }); err != nil {
		t.Fatalf("the lead's answer settles it: %v", err)
	}
}

func TestParseCriteria(t *testing.T) {
	got := ParseCriteria("Intro line\n- [ ] one\n  continued\n- [x] two\n* three\n1. four\n")
	want := []string{"one continued", "two", "three", "four"}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i, w := range want {
		if got[i].N != i+1 || got[i].Text != w {
			t.Errorf("%d: %+v", i, got[i])
		}
	}
	if got := ParseCriteria("just prose"); len(got) != 1 || got[0].Text != "just prose" {
		t.Errorf("%+v", got)
	}
	if got := ParseCriteria(""); got != nil {
		t.Errorf("%+v", got)
	}
}

func TestSection(t *testing.T) {
	md := "Bead: x\n\n## Acceptance criteria\n- [x] a\n\n## Derived acceptance criteria\n- [x] b\n- [x] c\n\n## Checks\nok"
	if got := Section(md, "Derived acceptance criteria"); got != "- [x] b\n- [x] c" {
		t.Errorf("%q", got)
	}
	if Section(md, "Missing") != "" {
		t.Error("missing section not empty")
	}
}

func TestBodyAndHandoff(t *testing.T) {
	in := input(2)
	rr := ReviewRecord{Verdict: "changes", Round: 2,
		Criteria:  []CriterionCheck{{1, true, "test A"}, {2, false, "no test"}},
		Earlier:   []EarlierCheck{{3, false, "still there"}},
		Items:     []Item{in.Earlier[0], {N: 4, Change: Change{Kind: "tests", File: "new.go", Line: 7, Problem: "untested", Fix: "add a test"}}},
		Followups: []Followup{{Title: "Later", Type: "improvement", Priority: 3, Why: "w"}}}
	body := rr.Body(in, "<!-- m -->")
	for _, w := range []string{"**Factory review: CHANGES** (round 2)", "Reviewed head: abc", "- [x] a — test A", "- [ ] b — no test",
		"- 3. still open — still there", "4. `new.go:7` — untested → add a test", "- Later (improvement, P3): w", "<!-- m -->"} {
		if !strings.Contains(body, w) {
			t.Errorf("body lacks %q:\n%s", w, body)
		}
	}
	if h := rr.Handoff(); h != "3. old.go — p → f\n4. new.go:7 — untested → add a test" {
		t.Errorf("handoff %q", h)
	}
}

func TestQuestionText(t *testing.T) {
	q := Question{Proposal: "I'll keep it.", Ask: "Which?",
		Options: []Option{{Choice: "Keep", Consequence: "nothing changes"}, {Choice: "Drop", Consequence: ""}}, Pick: "A", Why: "cheaper"}
	want := "I'll keep it.\n\nWhich?\n\nA) Keep: nothing changes\nB) Drop\nRecommended: A, because cheaper\n"
	if got := q.Text(); got != want {
		t.Errorf("%q", got)
	}
}

func TestQuestionCheck(t *testing.T) {
	cases := []struct {
		name, proposal, pick string
		want                 string // a substring of the error, or "" for none
	}{
		{"plain words", "I'll bound the wait to an hour so that nothing hangs on a quiet main branch.", "A", ""},
		{"a sha without digits is a word", "I'll keep the defaced banner.", "A", ""},
		{"code span", "I'll change `waitForMain`.", "A", "reads as code"},
		{"file name", "I'll edit ci.go so that it waits.", "A", "reads as code"},
		{"camelCase", "I'll bound waitForMain so that it ends.", "A", "reads as code"},
		{"snake_case", "I'll read committed_date first.", "A", "reads as code"},
		{"call", "I'll call Checks() once.", "A", "reads as code"},
		{"commit", "I'll revert 2e4aa60 first.", "A", "reads as code"},
		{"pick past the options", "I'll keep it.", "C", "not one of the 2 options"},
	}
	t.Run("an escalation parks nothing", func(t *testing.T) {
		q := Question{Proposal: "I'll keep it.", Ask: "?", Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y", Then: ThenPark}}, Pick: "A", Why: "w"}
		var errs []string
		q.check("/question", nil, &errs)
		if got := strings.Join(errs, "; "); !strings.Contains(got, "only the planner's questions") {
			t.Errorf("errors %q", got)
		}
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := Question{Proposal: c.proposal, Ask: "?", Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: c.pick, Why: "w"}
			var errs []string
			q.check("/question", nil, &errs)
			got := strings.Join(errs, "; ")
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Errorf("errors %q, want %q", got, c.want)
			}
		})
	}
}

func TestReviewBriefSinceDiff(t *testing.T) {
	cases := []struct {
		name string
		in   ReviewInput
		want bool
	}{
		{"first review", input(1), false},
		{"re-review in round 1", anchored(input(1)), true},
		{"round 2", input(2), true},
		{"round 2 without the last reviewed head", lost(input(2)), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			brief := c.in.Brief()
			if got := strings.Contains(brief, "since.diff"); got != c.want {
				t.Errorf("brief mentions since.diff: %v, want %v", got, c.want)
			}
			if strings.Contains(brief, "Last reviewed head: .") {
				t.Errorf("brief has an empty last reviewed head:\n%s", brief)
			}
		})
	}
}

// The brief counts rounds against the hard cap, so a round past the budget
// never reads "Round 4 of 3".
func TestReviewBriefRound(t *testing.T) {
	cases := []struct {
		name  string
		round int
		cap   int // 0 for an input saved before last_round existed
		want  string
	}{
		{"first round", 1, 6, "- Round 1 of 6.\n"},
		{"past the budget", 4, 6, "- Round 4 of 6.\n"},
		{"saved input without a cap", 3, 0, "- Round 3 of 3.\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := input(c.round)
			in.LastRound = c.cap
			if brief := in.Brief(); !strings.Contains(brief, c.want) {
				t.Errorf("brief lacks %q:\n%s", c.want, brief)
			}
		})
	}
}

func TestReviewRecordReviewed(t *testing.T) {
	cases := map[string]bool{"": false, VerdictNone: false, VerdictMerge: true, VerdictChanges: true, VerdictEscalate: true}
	for verdict, want := range cases {
		t.Run(verdict, func(t *testing.T) {
			if got := (ReviewRecord{Verdict: verdict}).Reviewed(); got != want {
				t.Errorf("Reviewed() = %v, want %v", got, want)
			}
		})
	}
}
