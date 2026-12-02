package pipeline

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

const prURL = "https://github.com/o/r/pull/7"

func reviewRec(run, head string, rr contract.ReviewRecord) runrec.Comment {
	w := runrec.Write{Run: run, Skill: runrec.SkillReview, Mode: "review", PR: prURL, Head: head, Review: &rr}
	return runrec.Comment{Author: run, Created: t0, Text: w.String()}
}

func TestReviews(t *testing.T) {
	item := func(n int) contract.Item {
		return contract.Item{N: n, Change: contract.Change{Kind: "bug", Problem: "p", Fix: "f"}}
	}
	f := func(title string) contract.Followup {
		return contract.Followup{Title: title, Type: "task", Priority: 3, Why: "w"}
	}
	h := hist(
		// An older text record from before typed results: counts, and its follow-ups carry over.
		rec(t0, "run: r0", "skill: review-pr", "pr: "+prURL, "head: h0", "verdict: changes", "followups:", "- Old idea | task | 2 | why"),
		reviewRec("r1", "h1", contract.ReviewRecord{Verdict: "changes", Round: 2, Items: []contract.Item{item(1), item(2)}, Followups: []contract.Followup{f("Old idea"), f("New idea")}}),
		rec(t0, "run: r2", "skill: review-pr", "pr: "+prURL, "head: h2", "verdict: none"),
		reviewRec("r3", "h3", contract.ReviewRecord{Verdict: "escalate", Round: 3, Items: []contract.Item{item(2), item(5)}}),
		reviewRec("rx", "hx", contract.ReviewRecord{Verdict: "changes", Round: 1}), // another PR below
	)
	h.Records[4].Fields["pr"] = "https://github.com/o/r/pull/8"
	rh := Reviews(h, prURL)
	if rh.Round != 3 {
		t.Errorf("round %d, want 3 (two changes verdicts; none and escalate do not count)", rh.Round)
	}
	if rh.LastReviewed != "h3" {
		t.Errorf("last reviewed %q, want h3 (verdict none is not a review)", rh.LastReviewed)
	}
	if len(rh.Earlier) != 2 || rh.Earlier[1].N != 5 || rh.NextItem != 6 {
		t.Errorf("earlier %+v next %d", rh.Earlier, rh.NextItem)
	}
	if len(rh.Followups) != 2 || rh.Followups[0].Title != "Old idea" || rh.Followups[0].Priority != 2 {
		t.Errorf("follow-ups %+v", rh.Followups)
	}
	legacy := Reviews(hist(rec(t0, "run: r0", "skill: review-pr", "pr: "+prURL, "head: h0", "verdict: changes", "handoff: 1) fix a 2) fix b")), prURL)
	if legacy.Round != 2 || legacy.EarlierText != "1) fix a 2) fix b" || len(legacy.Earlier) != 0 {
		t.Errorf("older text record: %+v", legacy)
	}
	if first := Reviews(hist(), prURL); first.Round != 1 || first.NextItem != 1 || first.LastReviewed != "" {
		t.Errorf("first review: %+v", first)
	}
}

func TestLeadAnswer(t *testing.T) {
	h := hist(
		rec(t0, "run: r1", "skill: review-pr", "verdict: escalate"),
		runrec.Comment{Text: "Go with A."},
		rec(t0, "run: d1", "skill: dispatcher", "mode: merge"),
		runrec.Comment{Text: "And keep it small."},
	)
	if got := LeadAnswer(h); got != "Go with A.\n\nAnd keep it small." {
		t.Errorf("%q", got)
	}
	h = hist(runrec.Comment{Text: "early note"}, rec(t0, "run: r1", "skill: implement-bead"))
	if got := LeadAnswer(h); got != "" {
		t.Errorf("an answer before the last skill record: %q", got)
	}
}

func TestDecideReview(t *testing.T) {
	in := contract.ReviewInput{Round: 2, MaxRounds: 3, NextItem: 6,
		Earlier: []contract.Item{{N: 2, Change: contract.Change{Kind: "bug", Problem: "two"}}, {N: 5, Change: contract.Change{Kind: "tests", Problem: "five"}}}}
	changes := contract.Review{Verdict: "changes",
		Earlier: []contract.EarlierCheck{{N: 2, Fixed: true}, {N: 5, Fixed: false}},
		Changes: []contract.Change{{Kind: "scope", Problem: "new one"}, {Kind: "bug", Problem: "new two"}}}

	rr, act := DecideReview(in, changes)
	if m, ok := act.(Move); !ok || m.To != beads.StageChanges {
		t.Fatalf("%#v", act)
	}
	var got []string
	for _, it := range rr.Items {
		got = append(got, it.Problem)
		if (it.Problem == "five") != (it.N == 5) {
			t.Errorf("an open earlier item must keep its number: %+v", it)
		}
	}
	if strings.Join(got, ",") != "five,new one,new two" || rr.Items[1].N != 6 || rr.Items[2].N != 7 {
		t.Errorf("items %+v", rr.Items)
	}

	in.Round = 3
	rr, act = DecideReview(in, changes)
	if _, ok := act.(Escalate); !ok || rr.Verdict != "escalate" || rr.Question == nil || len(rr.Items) != 3 {
		t.Fatalf("round limit: %#v %+v", act, rr)
	}

	// The lead answered the limit escalation: the items go to the author.
	in.Answer = "Go on, one more round."
	if _, act = DecideReview(in, changes); describe(act) != "Move:stage:changes" {
		t.Fatalf("after the lead's answer: %#v", act)
	}
	in.Answer = ""

	rr, act = DecideReview(in, contract.Review{Verdict: "merge"})
	if m, ok := act.(Move); !ok || m.To != beads.StageMerge || len(rr.Items) != 0 {
		t.Fatalf("merge: %#v %+v", act, rr)
	}
	q := &contract.Question{Ask: "?", Options: []contract.Option{{Choice: "a"}, {Choice: "b"}}, Pick: "A", Why: "w"}
	if _, act = DecideReview(in, contract.Review{Verdict: "escalate", Question: q}); act.(Escalate).Question != q {
		t.Fatalf("escalate: %#v", act)
	}
}

// A review starts only on green CI at the PR head.
func TestDecideReviewGatesOnCI(t *testing.T) {
	cases := []struct {
		ci   github.CI
		want string
	}{
		{github.CI{State: "pass"}, "Start"},
		{github.CI{State: "pending"}, "Move:stage:ci"},
		{github.CI{State: "fail", Failed: []github.Check{{Name: "test"}}}, "Move:stage:changes"},
	}
	for _, c := range cases {
		v := View{Bead: bead("b", beads.StageReview), History: hist(), PR: pr("a"), CI: c.ci}
		if got := describe(Decide(v, policy())); got != c.want {
			t.Errorf("%s: got %s, want %s", c.ci.State, got, c.want)
		}
	}
}
