package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

const prURL = "https://github.com/o/r/pull/7"

func reviewRec(run, head string, rr contract.ReviewRecord) Event {
	w := runrec.Write{Run: run, Skill: runrec.SkillReview, Mode: "review", PR: prURL, Head: head, Review: &rr}
	return recW(t0, w)
}

func TestReviews(t *testing.T) {
	item := func(n int) contract.Item {
		return contract.Item{N: n, Change: contract.Change{Kind: "bug", Problem: "p", Fix: "f"}}
	}
	other := reviewRec("rx", "hx", contract.ReviewRecord{Verdict: "changes", Round: 1})
	other.Record.PR = "https://github.com/o/r/pull/6" // an earlier PR
	h := hist(
		other,
		reviewRec("r0", "h0", contract.ReviewRecord{Verdict: "changes", Round: 1}),
		reviewRec("r1", "h1", contract.ReviewRecord{Verdict: "changes", Round: 2, Items: []contract.Item{item(1), item(2)}}),
		reviewRec("r2", "h2", contract.ReviewRecord{Verdict: "none"}),
		reviewRec("r3", "h3", contract.ReviewRecord{Verdict: "escalate", Round: 3, Items: []contract.Item{item(2), item(5)}}),
	)
	rh := Reviews(fold(h...), prURL, 3)
	if rh.Round != 3 {
		t.Errorf("round %d, want 3 (two changes verdicts; none, escalate and another PR's do not count)", rh.Round)
	}
	if rh.LastReviewed != "h3" {
		t.Errorf("last reviewed %q, want h3 (verdict none is not a review)", rh.LastReviewed)
	}
	if len(rh.Earlier) != 2 || rh.Earlier[1].N != 5 || rh.NextItem != 6 {
		t.Errorf("earlier %+v next %d", rh.Earlier, rh.NextItem)
	}
	if again := Reviews(fold(h...), "https://github.com/o/r/pull/6", 3); again.Round != 1 {
		t.Errorf("an earlier PR's reviews are gone once another PR is reviewed: %+v", again)
	}
	if rh.MaxRounds != 3 || rh.LastRound != 6 {
		t.Errorf("budget %d, cap %d, want 3 and 6 with no answer", rh.MaxRounds, rh.LastRound)
	}
	if a := Reviews(fold(append(h, answer("OK"))...), prURL, 3); a.MaxRounds != 5 || a.LastRound != 8 {
		t.Errorf("after an answer at 2 changes: budget %d, cap %d, want 5 and 8", a.MaxRounds, a.LastRound)
	}
	if first := Reviews(st(), prURL, 3); first.Round != 1 || first.NextItem != 1 || first.LastReviewed != "" {
		t.Errorf("first review: %+v", first)
	}
}

// The lead's answer starts the round budget over, so a review past the
// configured rounds does not ask the lead again each round. factory-7k0.4
// (PR 90): the lead answered a round-3 escalation, and rounds 4 and 5 each
// asked "one more round?" again. Past the budget, a round that fixes an
// earlier item goes on without the lead up to twice the budget
// (factory-mlpo).
func TestReviewBudgetAfterAnswer(t *testing.T) {
	changes := func(run string) Event {
		return reviewRec(run, "h"+run, contract.ReviewRecord{Verdict: "changes"})
	}
	impl := rec(t0, "run: i", "skill: implement-bead")
	// rounds are n changes verdicts, each followed by the author's run.
	rounds := func(from, n int) []Event {
		var h []Event
		for i := from; i < from+n; i++ {
			h = append(h, changes(fmt.Sprint(i)), impl)
		}
		return h
	}
	answered := append(rounds(1, 2), reviewRec("e", "he", contract.ReviewRecord{Verdict: "escalate"}), answer("OK"))
	after := func(n int) []Event { return append(slices.Clone(answered), rounds(3, n)...) }
	stuck := contract.Review{Verdict: "changes", Changes: []contract.Change{{Kind: "bug", Problem: "p", Fix: "f"}}}
	progress := stuck
	progress.Earlier = []contract.EarlierCheck{{N: 1, Fixed: true}, {N: 2}}
	cases := []struct {
		name   string
		h      []Event
		review contract.Review
		round  int
		want   string
	}{
		{"before the budget", rounds(1, 1), stuck, 2, "Move:stage:changes"},
		{"last round asks", rounds(1, 2), stuck, 3, "Escalate"},
		{"budgeted round with a fix goes on", rounds(1, 2), progress, 3, "Move:stage:changes"},
		{"round 5 with a fix goes on", rounds(1, 4), progress, 5, "Move:stage:changes"},
		{"round 5 without a fix asks", rounds(1, 4), stuck, 5, "Escalate"},
		{"round 6 asks even with a fix", rounds(1, 5), progress, 6, "Escalate"},
		{"right after the answer", answered, stuck, 3, "Move:stage:changes"},
		{"the round after the answer", after(1), stuck, 4, "Move:stage:changes"},
		{"budget spent again", after(2), stuck, 5, "Escalate"},
		{"budget spent again with a fix", after(2), progress, 5, "Move:stage:changes"},
		{"cap counted from the answer", after(4), progress, 7, "Move:stage:changes"},
		{"cap reached again", after(5), progress, 8, "Escalate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := fold(c.h...)
			rh := Reviews(s, prURL, 3)
			if rh.Round != c.round {
				t.Fatalf("round %d, want %d", rh.Round, c.round)
			}
			in := contract.ReviewInput{Round: rh.Round, MaxRounds: rh.MaxRounds, LastRound: rh.LastRound, NextItem: rh.NextItem, Answer: s.Answer}
			if _, act := DecideReview(in, c.review); !strings.HasPrefix(describe(act), c.want) {
				t.Errorf("round %d of %d (cap %d): %s, want %s", rh.Round, rh.MaxRounds, rh.LastRound, describe(act), c.want)
			}
		})
	}
}

// Rounds that each fix an earlier item reach the cap before the lead hears
// of them: every round's record goes into the next round's history.
func TestReviewRoundsThatFix(t *testing.T) {
	impl := rec(t0, "run: i", "skill: implement-bead")
	var h []Event
	for round := 1; round <= 6; round++ {
		rh := Reviews(fold(h...), prURL, 3)
		if rh.Round != round {
			t.Fatalf("round %d, want %d", rh.Round, round)
		}
		in := contract.ReviewInput{Round: rh.Round, MaxRounds: rh.MaxRounds, LastRound: rh.LastRound, Earlier: rh.Earlier, NextItem: rh.NextItem}
		// The review fixes the oldest open item and raises a new one.
		r := contract.Review{Verdict: "changes", Changes: []contract.Change{{Kind: "bug", Problem: fmt.Sprint("p", round), Fix: "f"}}}
		for i, it := range in.Earlier {
			r.Earlier = append(r.Earlier, contract.EarlierCheck{N: it.N, Fixed: i == 0})
		}
		if round > 1 && len(r.Earlier) == 0 {
			t.Fatalf("round %d has no open item to fix", round)
		}
		rr, act := DecideReview(in, r)
		want := "Move:stage:changes"
		if round == 6 {
			want = "Escalate"
		}
		if describe(act) != want {
			t.Fatalf("round %d of %d (cap %d): %s, want %s", rh.Round, rh.MaxRounds, rh.LastRound, describe(act), want)
		}
		h = append(h, reviewRec(fmt.Sprint(round), fmt.Sprint("h", round), rr), impl)
	}
}

func TestLeadAnswer(t *testing.T) {
	lead := answer
	h := hist(
		rec(t0, "run: r1", "skill: review-pr", "verdict: escalate"),
		lead("Go with A."),
		rec(t0, "run: d1", "skill: dispatcher", "mode: merge"),
		lead("And keep it small."),
	)
	if got := fold(h...).Answer; got != "Go with A.\n\nAnd keep it small." {
		t.Errorf("%q", got)
	}
	h = hist(lead("early note"), rec(t0, "run: r1", "skill: implement-bead"))
	if got := fold(h...).Answer; got != "" {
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
	if m, ok := act.(Move); !ok || m.To != beadtype.StageChanges {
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

	stuck := changes
	stuck.Earlier = []contract.EarlierCheck{{N: 2}, {N: 5}}
	past := []struct {
		name   string
		round  int
		cap    int
		answer string
		review contract.Review
		ask    string // "" for a move to changes
	}{
		{"budgeted round with a fix goes to the author", 3, 6, "", changes, ""},
		{"budgeted round without a fix asks", 3, 6, "", stuck, "Review round 3 fixed none of the earlier items"},
		{"round 5 with a fix goes to the author", 5, 6, "", changes, ""},
		{"cap asks even with a fix", 6, 6, "", changes, "Review round 6 reached the cap of 6 rounds"},
		{"past the cap asks", 7, 6, "", changes, "Review round 7 reached the cap of 6 rounds"},
		// The lead answered the limit escalation: the items go to the author.
		{"answer without a fix", 3, 6, "Go on, one more round.", stuck, ""},
		{"answer at the cap", 6, 6, "Go on, one more round.", stuck, ""},
		// A review input saved before last_round existed: its cap is the
		// budget, as it was then.
		{"saved input without a cap", 3, 0, "", changes, "Review round 3 reached the cap of 3 rounds"},
	}
	for _, c := range past {
		t.Run(c.name, func(t *testing.T) {
			in := in
			in.Round, in.MaxRounds, in.LastRound, in.Answer = c.round, 3, c.cap, c.answer
			rr, act := DecideReview(in, c.review)
			if c.ask == "" {
				if describe(act) != "Move:stage:changes" || rr.Verdict != "changes" || rr.Question != nil {
					t.Fatalf("want a move to changes: %#v %+v", act, rr)
				}
				return
			}
			if _, ok := act.(Escalate); !ok || rr.Verdict != "escalate" || rr.Question == nil || len(rr.Items) == 0 {
				t.Fatalf("want an escalation: %#v %+v", act, rr)
			}
			if q := rr.Question; !strings.HasPrefix(q.Ask, c.ask) || len(q.Options) != 2 || q.Options[0].Choice != "Another round" || q.Pick != "A" {
				t.Errorf("question %+v, want an ask starting %q", q, c.ask)
			}
		})
	}

	rr, act = DecideReview(in, contract.Review{Verdict: "merge"})
	if m, ok := act.(Move); !ok || m.To != beadtype.StageMerge || len(rr.Items) != 0 {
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
		ci   ghtype.CI
		want string
	}{
		{ghtype.CI{State: "pass"}, "Start"},
		{ghtype.CI{State: "pending"}, "Move:stage:ci"},
		{ghtype.CI{State: "fail", Failed: []ghtype.Check{{Name: "test"}}}, "Move:stage:changes"},
	}
	for _, c := range cases {
		t.Run(c.ci.State, func(t *testing.T) {
			v := View{Bead: bead("b", beadtype.StageReview), State: st(), PR: pr("a"), CI: c.ci, Main: ghtype.CI{State: "pass"}}
			if got := describe(Decide(v, policy())); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestMergeFollowups(t *testing.T) {
	fs := []contract.Followup{
		{Title: "Empty input panics", Type: "bug", Priority: 2, Why: "no lines: index out of range", Commit: "abcdef1"},
		{Title: "Cache the thing", Type: "improvement", Priority: 3, Why: "saves a call", Commit: "abcdef1"},
	}
	ms := []Merged{{Commit: "abcdef1234", PR: "pr/1"}}
	cases := []struct {
		name string
		h    []Event
		want []string // title:type:status:escaped-from
	}{
		{"no merge review", hist(reviewRec("r1", "h1", contract.ReviewRecord{Verdict: "changes", Round: 1})), nil},
		{"bug open, improvement deferred", hist(
			reviewRec("r1", "h1", contract.ReviewRecord{Verdict: "changes", Round: 1}),
			reviewRec("r2", "h2", contract.ReviewRecord{Verdict: "merge", Round: 2, Followups: fs}),
		), []string{"Empty input panics:bug::pr/1", "Cache the thing:task:deferred:"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, f := range MergeFollowups(fold(c.h...), "f-1", prURL, ms) {
				s, from := f.Spec, ""
				if f.Escape != nil {
					from = f.Escape.PR
				}
				got = append(got, s.Title+":"+s.Type+":"+s.Status+":"+from)
				if len(s.Deps) != 1 || s.Deps[0] != "discovered-from:f-1" || !strings.Contains(s.Description, prURL) {
					t.Errorf("spec %+v", s)
				}
			}
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// A merge verdict whose change carries a risk the bead was not allowed asks
// the lead, keeping the merge verdict so Approve needs no second review.
func TestDecideReviewNewRisks(t *testing.T) {
	in := contract.ReviewInput{Round: 1, MaxRounds: 3, Allowed: []string{"dependency"}}
	for _, c := range []struct {
		name  string
		risks []string
		want  string
		new   []string
	}{
		{"none", nil, "Move:stage:merge", nil},
		{"allowed", []string{"dependency"}, "Move:stage:merge", nil},
		{"new", []string{"dependency", "design", "factory-rules", "design"}, "Escalate", []string{"design", "factory-rules"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rr, act := DecideReview(in, contract.Review{Verdict: "merge", Risks: c.risks})
			if got := describe(act); !strings.HasPrefix(got, c.want) {
				t.Fatalf("got %s, want %s", got, c.want)
			}
			if !slices.Equal(rr.NewRisks, c.new) || rr.Verdict != "merge" {
				t.Errorf("record %+v, want new risks %v and the merge verdict kept", rr, c.new)
			}
			if c.new != nil && (rr.Question == nil || act.(Escalate).Question != rr.Question) {
				t.Errorf("no risk question: %+v", rr.Question)
			}
		})
	}
}

// A risk the reviewer finds in the diff needs no yes from the lead when the
// goal the bead serves says the words the reviewer quotes; any other risk
// still asks the lead.
func TestDecideReviewCoveredRisks(t *testing.T) {
	sound := &contract.Goal{ID: "sound-code", Goal: "Restructure code that fights its model.", Done: "No workaround is left."}
	quote := contract.CoveredRisks{{Risk: "design", Quote: "restructure code that fights its model"}}
	for _, c := range []struct {
		name    string
		goal    *contract.Goal
		risks   []string
		covered contract.CoveredRisks
		want    string
		new     []string
	}{
		{"covered by the goal's words", sound, []string{"design"}, quote, "Move:stage:merge", nil},
		{"covered and allowed", sound, []string{"design", "dependency"}, quote, "Move:stage:merge", nil},
		{"an uncovered risk beside it", sound, []string{"design", "ci-workflows"}, quote, "Escalate", []string{"ci-workflows"}},
		{"the bead serves a goal, the risk is not claimed", sound, []string{"design"}, nil, "Escalate", []string{"design"}},
		{"no goal", nil, []string{"design"}, quote, "Escalate", []string{"design"}},
		{"words the goal does not say", sound, []string{"ci-workflows"}, contract.CoveredRisks{{Risk: "ci-workflows", Quote: "change CI freely"}}, "Escalate", []string{"ci-workflows"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := contract.ReviewInput{Round: 1, MaxRounds: 3, Allowed: []string{"dependency"}, Goal: c.goal,
				// What the bead was shaped with is no cover: the review claims it.
				Covered: []contract.Covered{{Risk: "ci-workflows", Goal: "sound-code", Quote: "restructure code"}}}
			rr, act := DecideReview(in, contract.Review{Verdict: "merge", Risks: c.risks, Covered: c.covered})
			if got := describe(act); !strings.HasPrefix(got, c.want) {
				t.Fatalf("got %s, want %s", got, c.want)
			}
			if !slices.Equal(rr.NewRisks, c.new) {
				t.Errorf("new risks %v, want %v", rr.NewRisks, c.new)
			}
			if c.goal != nil && len(c.covered) > 0 && (len(rr.Covered) != 1 || rr.Covered[0].Goal != c.goal.ID) {
				t.Errorf("recorded cover %+v, want it under goal %s", rr.Covered, c.goal.ID)
			}
		})
	}
}
