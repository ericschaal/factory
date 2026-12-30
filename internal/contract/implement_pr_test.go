package contract

import (
	"strings"
	"testing"
)

func TestPRBodyAndReply(t *testing.T) {
	in := implementInput("new")
	r := done(in, "0123456789abcdef")
	r.Choices = []string{"kept the old name"}
	r.Reproduced = "TestX fails on main: got 1, want 2\nTestX passes at the head"
	body := r.PRBody(in, []string{"b-9"})
	for _, w := range []string{"Bead: b-1 — Do it", "did it", "## Acceptance criteria\n- [x] a — TestA", "## Choices made\n- kept the old name",
		"## Reproduction\nTestX fails on main: got 1, want 2\nTestX passes at the head\n",
		"## Filed\nb-9", "`go test ./...`: passed locally at 0123456789ab"} {
		if !strings.Contains(body, w) {
			t.Errorf("PR body lacks %q:\n%s", w, body)
		}
	}
	// The reviewer reads a derived list back from the body.
	in.Criteria, r.Criteria = nil, nil
	r.Derived = []Derived{{"x works", "TestX"}}
	if got := ParseCriteria(Section(r.PRBody(in, nil), "Derived acceptance criteria")); len(got) != 1 || !strings.HasPrefix(got[0].Text, "x works") {
		t.Errorf("derived round trip: %+v", got)
	}
	// A later run's body keeps what earlier runs filed.
	ch := implementInput("changes")
	ch.PR.Body = body
	if got := Section(done(ch, "h1").PRBody(ch, []string{"b-10", "b-9"}), "Filed"); got != "b-10, b-9" {
		t.Errorf("filed after a rewrite: %q", got)
	}
	reply := done(ch, "h1").Reply("<!-- m -->")
	if !strings.Contains(reply, "4. fixed — fixed") || !strings.Contains(reply, "<!-- m -->") {
		t.Errorf("reply:\n%s", reply)
	}
}

// A changes run that shows a failed check fails the same on the base hands
// over with no commit: the PR body it opened with said the tests passed, and
// now says what fails and who owns it.
func TestFlakyBody(t *testing.T) {
	in := implementInput("changes")
	in.Items = nil
	in.Failed = []CIFailed{{Check: "go / test"}, {Check: "e2e"}}
	in.PR.Body = done(implementInput("new"), "s0").PRBody(implementInput("new"), []string{"b-9"})
	if !strings.Contains(in.PR.Body, "passed locally") {
		t.Fatalf("the starting body does not say the tests passed:\n%s", in.PR.Body)
	}
	r := Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"go / test", "e2e"}, OnBase: []string{"go / test"},
		Evidence: "TestLogin fails the same on main at s0; b-7 owns it"}}}
	body := r.FlakyBody(in)
	want := "CI at s0: go / test fail only the way they fail on main: TestLogin fails the same on main at s0; b-7 owns it"
	if got := Section(body, "Checks"); got != want {
		t.Errorf("checks section %q, want %q\n%s", got, want, body)
	}
	if strings.Contains(body, "passed locally") || Section(body, "Filed") != "b-9" || !strings.HasPrefix(body, "Bead: b-1") {
		t.Errorf("body lost its other sections or kept the pass:\n%s", body)
	}
	if again := (Implement{Outcome: Outcome{Kind: "flaky", Flaky: r.Outcome.Flaky}}).FlakyBody(ImplementInput{PR: &PR{Body: body}, Base: "main", Start: "s0"}); again != body {
		t.Errorf("not stable on a second apply:\n%s\n---\n%s", body, again)
	}
	r.Outcome.Flaky.OnBase = nil
	if got := r.FlakyBody(in); got != "" {
		t.Errorf("a flake not on the base rewrote the body:\n%s", got)
	}
}

func TestPRBodyBaseFails(t *testing.T) {
	in := implementInput("new")
	r := done(in, "0123456789abcdef")
	r.Outcome.BaseFails = "TestLogin fails the same on main; b-7 owns it"
	body := r.PRBody(in, nil)
	want := "`go test ./...`: at 0123456789ab, fails only the way it fails on main: TestLogin fails the same on main; b-7 owns it"
	if !strings.Contains(body, want) || strings.Contains(body, "passed locally") {
		t.Errorf("PR body lacks %q:\n%s", want, body)
	}
}
