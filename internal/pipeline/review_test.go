package pipeline

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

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
	if first := Reviews(st(), prURL, 3); first.Round != 1 || first.NextItem != 1 || first.LastReviewed != "" {
		t.Errorf("first review: %+v", first)
	}
}

func TestReviewCriteria(t *testing.T) {
	const body = "## Derived acceptance criteria\n- [x] from PR\n\n## Checks\npassed"
	for name, c := range map[string]struct {
		bead, body string
		want       []contract.Criterion
		derived    bool
	}{
		"bead takes precedence": {
			bead: "- [ ] from bead", body: body,
			want: []contract.Criterion{{N: 1, Text: "from bead"}},
		},
		"only derived criteria": {
			body: body,
			want: []contract.Criterion{{N: 1, Text: "from PR"}}, derived: true,
		},
		"neither": {body: "## Checks\npassed"},
	} {
		t.Run(name, func(t *testing.T) {
			got, derived := ReviewCriteria(c.bead, c.body)
			if !reflect.DeepEqual(got, c.want) || derived != c.derived {
				t.Errorf("ReviewCriteria = (%+v, %t), want (%+v, %t)", got, derived, c.want, c.derived)
			}
		})
	}
}

func TestReviewCheckNames(t *testing.T) {
	checks := []ghtype.Check{
		{Name: "test", WorkflowName: "ci"},
		{Context: "ci/legacy"},
		{Name: "lint", Context: "ignored"},
		{Name: "test", WorkflowName: "nightly"},
		{Context: "ci/legacy"},
	}
	for name, c := range map[string]struct {
		checks   []ghtype.Check
		required []string
		want     []string
	}{
		"required in their own order":  {checks: checks, required: []string{"lint", "test"}, want: []string{"lint", "test"}},
		"required missing from the PR": {checks: checks, required: []string{"lint", "absent", "test"}, want: []string{"lint", "absent", "test"}},
		"required with no PR checks":   {required: []string{"lint"}, want: []string{"lint"}},
		"labels once each in PR order": {checks: checks, want: []string{"test", "ci/legacy", "lint"}},
		"empty required list":          {checks: checks, required: []string{}, want: []string{"test", "ci/legacy", "lint"}},
		"no checks":                    {want: nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReviewCheckNames(c.checks, c.required); !reflect.DeepEqual(got, c.want) {
				t.Errorf("ReviewCheckNames = %#v, want %#v", got, c.want)
			}
		})
	}
}

// The lead's answer starts the round budget over, so a review past the
// configured rounds does not ask the lead again each round. factory-7k0.4
// (PR 90): the lead answered a round-3 escalation, and rounds 4 and 5 each
// asked "one more round?" again.
func TestReviewBudgetAfterAnswer(t *testing.T) {
	changes := func(run string) Event {
		return reviewRec(run, "h"+run, contract.ReviewRecord{Verdict: "changes"})
	}
	impl := rec(t0, "run: i", "skill: implement-bead")
	fix := contract.Review{Verdict: "changes", Changes: []contract.Change{{Kind: "bug", Problem: "p", Fix: "f"}}}
	cases := []struct {
		name string
		h    []Event
		want string
	}{
		{"last round asks", hist(changes("1"), impl, changes("2"), impl), "Escalate"},
		{"right after the answer", hist(changes("1"), impl, changes("2"),
			reviewRec("3", "h3", contract.ReviewRecord{Verdict: "escalate"}), answer("OK")), "Move:stage:changes"},
		{"the round after the answer", hist(changes("1"), impl, changes("2"),
			reviewRec("3", "h3", contract.ReviewRecord{Verdict: "escalate"}), answer("OK"),
			changes("3"), impl), "Move:stage:changes"},
		{"budget spent again", hist(changes("1"), impl, changes("2"),
			reviewRec("3", "h3", contract.ReviewRecord{Verdict: "escalate"}), answer("OK"),
			changes("3"), impl, changes("4"), impl), "Escalate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := fold(c.h...)
			rh := Reviews(s, prURL, 3)
			in := contract.ReviewInput{Round: rh.Round, MaxRounds: rh.MaxRounds, NextItem: rh.NextItem, Answer: s.Answer}
			if _, act := DecideReview(in, fix); !strings.HasPrefix(describe(act), c.want) {
				t.Errorf("round %d of %d: %s, want %s", rh.Round, rh.MaxRounds, describe(act), c.want)
			}
		})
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
	in := contract.ReviewInput{Round: 5, MaxRounds: 6, NextItem: 6,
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

	in.Round = 6
	rr, act = DecideReview(in, changes)
	if _, ok := act.(Escalate); !ok || rr.Verdict != "changes" || rr.Question == nil || len(rr.Items) != 3 {
		t.Fatalf("round limit: %#v %+v", act, rr)
	}
	// Another round sends the items to the author, with no second review
	// of this head.
	if o, _ := rr.Question.Choice("A"); o.Choice != "Another round" || o.To != beadtype.StageChanges {
		t.Fatalf("round limit: option A is %+v, want Another round to %s", o, beadtype.StageChanges)
	}

	// The lead answered the limit escalation: the items go to the author.
	in.Answer = "Go on, one more round."
	if _, act = DecideReview(in, changes); describe(act) != "Move:stage:changes" {
		t.Fatalf("after the lead's answer: %#v", act)
	}
	in.Answer = ""

	rr, act = DecideReview(in, contract.Review{Verdict: "merge"})
	if m, ok := act.(Move); !ok || m.To != beadtype.StageMerge || len(rr.Items) != 0 {
		t.Fatalf("merge: %#v %+v", act, rr)
	}
	q := &contract.Question{Ask: "?", Options: []contract.Option{{Choice: "a"}, {Choice: "b"}}, Pick: "A", Why: "w"}
	in.Round = 2
	_, act = DecideReview(in, contract.Review{Verdict: "escalate", Question: q})
	if e, ok := act.(Escalate); !ok || e.Question != q {
		t.Fatalf("early escalation: %#v", act)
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

// The proposal is all the lead reads before OK, so it names each risk they
// would accept, and only those; the answer grants the same ones.
func TestDecideReviewRiskProposal(t *testing.T) {
	in := contract.ReviewInput{Round: 1, MaxRounds: 3, Allowed: []string{"dependency"}}
	for _, c := range []struct {
		name   string
		risks  []string
		asked  []string
		grants []string
	}{
		{"one", []string{"ci-workflows"}, []string{"ci-workflows"}, []string{beadtype.AllowWorkflows}},
		{"several, beside an allowed one", []string{"design", "dependency", "security"}, []string{"security", "design"}, []string{"risk:security", "risk:design"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rr, act := DecideReview(in, contract.Review{Verdict: contract.VerdictMerge, Risks: c.risks})
			e, ok := act.(Escalate)
			if !ok || e.Question == nil {
				t.Fatalf("got %#v, want a question for the lead", act)
			}
			if rr.Verdict != contract.VerdictMerge {
				t.Errorf("verdict %q, want merge kept for the reviewed head", rr.Verdict)
			}
			for _, r := range beadtype.Risks {
				if got, want := strings.Contains(e.Question.Proposal, r.Words), slices.Contains(c.asked, r.Name); got != want {
					t.Errorf("proposal %q names %s: %v, want %v", e.Question.Proposal, r.Name, got, want)
				}
			}
			s := State{Question: e.Question}
			for _, press := range []string{"ok", "A"} {
				got, ok := Choose(s, press)
				if !ok || got.Step != ChoiceAnswer || got.To != beadtype.StageMerge || !slices.Equal(got.Grants, c.grants) {
					t.Errorf("Approve (%s) = %+v, want %v granted and a move to %s", press, got, c.grants, beadtype.StageMerge)
				}
			}
			if got, ok := Choose(s, "B"); !ok || got.Step != ChoiceClose || got.Why != "Deny" || len(got.Grants) != 0 || got.To != "" {
				t.Errorf("Deny = %+v, want the bead closed and nothing granted", got)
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

func TestReReviewFrom(t *testing.T) {
	for name, c := range map[string]struct {
		changed, ancestor, mergedBase bool
		want                          string
	}{
		"unchanged":         {ancestor: true, want: ""},
		"new commits":       {changed: true, ancestor: true, want: "reviewed"},
		"force-pushed":      {changed: true, want: "base"},
		"merged its base":   {changed: true, ancestor: true, mergedBase: true, want: "base"},
		"unchanged, merged": {ancestor: true, mergedBase: true, want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReReviewFrom("reviewed", "base", c.changed, c.ancestor, c.mergedBase); got != c.want {
				t.Errorf("ReReviewFrom = %q, want %q", got, c.want)
			}
		})
	}
}

func TestReviewVerdictDetail(t *testing.T) {
	earlierRR, _ := DecideReview(
		contract.ReviewInput{
			Round: 2, MaxRounds: 3, NextItem: 3,
			Earlier: []contract.Item{
				{N: 1, Change: contract.Change{Kind: "bug", Problem: "already fixed"}},
				{N: 2, Change: contract.Change{Kind: "tests", Problem: "edge case uncovered"}},
			},
		},
		contract.Review{
			Verdict: contract.VerdictChanges,
			Earlier: []contract.EarlierCheck{{N: 1, Fixed: true}, {N: 2, Fixed: false}},
			Changes: []contract.Change{{Kind: "criterion", Problem: "criterion 2 missing"}},
		},
	)
	lastRoundRR, _ := DecideReview(
		contract.ReviewInput{Round: 3, MaxRounds: 3, NextItem: 1},
		contract.Review{
			Verdict: contract.VerdictChanges,
			Changes: []contract.Change{{Kind: "scope", Problem: "touched unrelated package"}},
		},
	)
	longProblem := "first line of problem\n\tsecond line with details\n" + strings.Repeat("word ", 80)

	cases := []struct {
		name       string
		rr         contract.ReviewRecord
		want       string
		wantPrefix string
		wantKinds  []string
		wantCut    bool
	}{
		{
			name: "one item",
			rr: contract.ReviewRecord{
				Verdict: contract.VerdictChanges, Round: 1,
				Items: []contract.Item{{N: 1, Change: contract.Change{Kind: "bug", Problem: "nil pointer in parse"}}},
			},
			want: "changes (round 1): bug — nil pointer in parse",
		},
		{
			name: "several items of different kinds",
			rr: contract.ReviewRecord{
				Verdict: contract.VerdictChanges, Round: 1,
				Items: []contract.Item{
					{N: 1, Change: contract.Change{Kind: "bug", Problem: "nil pointer"}},
					{N: 2, Change: contract.Change{Kind: "tests", Problem: "missing table test"}},
					{N: 3, Change: contract.Change{Kind: "rules", Problem: "comment restates code"}},
				},
			},
			want: "changes (round 1): bug, tests, rules — nil pointer; missing table test; comment restates code",
		},
		{
			name: "duplicate kinds deduplicated in order",
			rr: contract.ReviewRecord{
				Verdict: contract.VerdictChanges, Round: 1,
				Items: []contract.Item{
					{N: 1, Change: contract.Change{Kind: "bug", Problem: "first bug"}},
					{N: 2, Change: contract.Change{Kind: "tests", Problem: "missing test"}},
					{N: 3, Change: contract.Change{Kind: "bug", Problem: "second bug"}},
				},
			},
			want: "changes (round 1): bug, tests — first bug; missing test; second bug",
		},
		{
			name: "earlier item still open",
			rr:   earlierRR,
			want: "changes (round 2): tests, criterion — edge case uncovered; criterion 2 missing",
		},
		{
			name: "last allowed round keeps changes detail",
			rr:   lastRoundRR,
			want: "changes (round 3): scope — touched unrelated package",
		},
		{
			name: "long multi-line problem cut to limit",
			rr: contract.ReviewRecord{
				Verdict: contract.VerdictChanges, Round: 1,
				Items: []contract.Item{
					{N: 1, Change: contract.Change{Kind: "bug", Problem: longProblem}},
					{N: 2, Change: contract.Change{Kind: "structure", Problem: "line a\nline b"}},
				},
			},
			wantPrefix: "changes (round 1): bug, structure — first line of problem second line with details ",
			wantKinds:  []string{"bug", "structure"},
			wantCut:    true,
		},
		{
			name: "changes with no items",
			rr:   contract.ReviewRecord{Verdict: contract.VerdictChanges, Round: 1},
			want: "changes (round 1)",
		},
		{
			name: "merge verdict",
			rr:   contract.ReviewRecord{Verdict: contract.VerdictMerge, Round: 2},
			want: "merge (round 2)",
		},
		{
			name: "escalate verdict",
			rr: contract.ReviewRecord{
				Verdict: contract.VerdictEscalate, Round: 1,
				Items: []contract.Item{{N: 1, Change: contract.Change{Kind: "bug", Problem: "ignored"}}},
			},
			want: "escalate (round 1)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReviewVerdictDetail(tc.rr)
			if strings.ContainsAny(got, "\r\n") {
				t.Errorf("ReviewVerdictDetail returned multiple lines: %q", got)
			}
			if tc.want != "" && got != tc.want {
				t.Errorf("ReviewVerdictDetail = %q, want %q", got, tc.want)
			}
			if tc.wantPrefix != "" && !strings.HasPrefix(got, tc.wantPrefix) {
				t.Errorf("ReviewVerdictDetail = %q, want prefix %q", got, tc.wantPrefix)
			}
			for _, k := range tc.wantKinds {
				if !strings.Contains(got, k) {
					t.Errorf("ReviewVerdictDetail = %q, missing kind %q", got, k)
				}
			}
			if tc.wantCut {
				if !strings.HasSuffix(got, "…") {
					t.Errorf("ReviewVerdictDetail = %q, want cut with ellipsis", got)
				}
				if n := utf8.RuneCountInString(got); n != reviewDetailLimit+1 {
					t.Errorf("rune count = %d, want %d", n, reviewDetailLimit+1)
				}
			}
		})
	}
}
