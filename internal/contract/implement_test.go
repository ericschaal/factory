package contract

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/schema"
)

func implementInput(mode string) ImplementInput {
	in := ImplementInput{Mode: mode, Base: "main", Start: "s0", Test: "go test ./...",
		Bead:     Bead{ID: "b-1", Title: "Do it"},
		Criteria: []Criterion{{1, "a"}, {2, "b"}}}
	if mode == "changes" {
		in.PR = &PR{Number: 7, Head: "s0"}
		in.Items = []Item{{N: 4, Change: Change{Kind: "bug", Problem: "p", Fix: "f"}}}
	}
	return in
}

func done(in ImplementInput, head string) Implement {
	r := Implement{Outcome: Outcome{Kind: "done"}, Title: "feat: b-1", Summary: "did it", Tested: head}
	for _, c := range in.Criteria {
		r.Criteria = append(r.Criteria, Evidence{N: c.N, Evidence: "TestA"})
	}
	for _, it := range in.Items {
		r.Answers = append(r.Answers, EarlierCheck{N: it.N, Fixed: true, Note: "fixed"})
	}
	return r
}

func TestImplementCheck(t *testing.T) {
	moved := Worktree{Head: "h1", Clean: true, Ahead: 2}
	q := &Question{Ask: "?", Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	cases := []struct {
		name string
		mode string
		wt   Worktree
		edit func(*ImplementInput, *Implement)
		want string
	}{
		{"new done", "new", moved, func(*ImplementInput, *Implement) {}, ""},
		{"changes done", "changes", moved, func(*ImplementInput, *Implement) {}, ""},
		{"dirty", "new", Worktree{Head: "h1", Ahead: 1}, func(*ImplementInput, *Implement) {}, "uncommitted changes"},
		{"nothing on the branch", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) { r.Tested = "s0" }, "no commits beyond main"},
		{"review items already met, no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(_ *ImplementInput, r *Implement) { r.Tested = "s0" }, ""},
		{"CI failure with no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "s0"
			in.Failed = []CIFailed{{Check: "test"}}
		}, "nothing was committed since s0"},
		{"CI fix an earlier round committed, not yet on the PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "s0"
			in.Failed = []CIFailed{{Check: "test"}}
			in.PR.Head = "p0"
		}, ""},
		{"reset to the PR head", "changes", Worktree{Head: "p0", Clean: true, Ahead: 2}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}}
			in.PR.Head = "p0"
		}, "nothing was committed since p0"},
		{"no PR, no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "s0"
			in.PR = nil
		}, "nothing was committed since s0"},
		{"no PR, new commit", "changes", moved, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.PR = nil
		}, ""},
		{"tested elsewhere", "new", moved, func(_ *ImplementInput, r *Implement) { r.Tested = "old" }, `"old" is not the head h1`},
		{"no title for a new PR", "new", moved, func(_ *ImplementInput, r *Implement) { r.Title = " " }, "give its title"},
		{"criterion missing", "new", moved, func(_ *ImplementInput, r *Implement) { r.Criteria = r.Criteria[1:] }, "criterion 1 is not answered"},
		{"item missing", "changes", moved, func(_ *ImplementInput, r *Implement) { r.Answers = nil }, "review item 4 is not answered"},
		{"derive when none", "new", moved, func(in *ImplementInput, r *Implement) { in.Criteria, r.Criteria = nil, nil }, "derive them"},
		{"derived", "new", moved, func(in *ImplementInput, r *Implement) {
			in.Criteria, r.Criteria = nil, nil
			r.Derived = []Derived{{"x works", "TestX"}}
		}, ""},
		{"derived beside criteria", "new", moved, func(_ *ImplementInput, r *Implement) { r.Derived = []Derived{{"x", "y"}} }, "leave derived empty"},
		{"flaky", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "red on main"}}}
		}, ""},
		{"flaky: fails the same on the base branch, no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"},
				Evidence: "TestLogin fails the same way on the untouched base branch; b-7 owns it"}}}
		}, ""},
		{"flaky on the base, a check it did not name", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}, {Check: "lint"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, OnBase: []string{"lint"}, Evidence: "e"}}}
		}, `/flaky/on_base/0: "lint" is not in checks`},
		{"done, failing only as the base branch does", "new", moved, func(_ *ImplementInput, r *Implement) {
			r.Outcome.BaseFails = "TestLogin fails the same on main at s0; b-7 owns it"
		}, ""},
		{"done, failing as the base does, tested elsewhere", "new", moved, func(_ *ImplementInput, r *Implement) {
			r.Tested, r.Outcome.BaseFails = "s0", "TestLogin fails the same on main"
		}, `"s0" is not the head h1`},
		{"flaky without a failure", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "e"}}}
		}, "no check failed"},
		{"flaky names a passing check", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"lint"}, Evidence: "e"}}}
		}, `"lint" did not fail`},
		{"flaky with changes made", "changes", moved, func(in *ImplementInput, r *Implement) {
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "e"}}}
		}, "the worktree moved"},
		{"flaky after the base was merged in", "changes", Worktree{Head: "m1", Clean: true, Ahead: 2}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed, in.Merge = []CIFailed{{Check: "test"}}, "clean"
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "e"}}}
		}, "return done to push the merge"},
		{"CI failure, done with only the base merged in", "changes", Worktree{Head: "m1", Clean: true, Ahead: 2}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "m1"
			in.Failed, in.Merge = []CIFailed{{Check: "test"}}, "clean"
		}, ""},
		{"escalate", "new", Worktree{Head: "s0", Clean: false}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: q}}
		}, ""},
		{"escalate with the work done and tested", "new", moved, func(in *ImplementInput, r *Implement) {
			// A model that finished the bead once picked escalate and filled
			// the question with one word throughout.
			*r = done(*in, "h1")
			r.Outcome = Outcome{Kind: "escalate", Question: &Question{Proposal: "Placeholder", Ask: "Placeholder",
				Options: []Option{{Choice: "Placeholder", Consequence: "Placeholder"}, {Choice: "Placeholder", Consequence: "Placeholder"}},
				Pick:    "A", Why: "Placeholder"}}
		}, "tested is for done only"},
		{"escalate with then close", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: &Question{Ask: "?",
				Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "Close it", Consequence: "nothing to build", Then: ThenClose}},
				Pick:    "B", Why: "already on main"}}}
		}, ""},
		{"escalate with two then close", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: &Question{Ask: "?",
				Options: []Option{{Choice: "a", Consequence: "x", Then: ThenClose}, {Choice: "b", Consequence: "y", Then: ThenClose}},
				Pick:    "A", Why: "w"}}}
		}, "another option already does close"},
		{"escalate with then park", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: &Question{Ask: "?",
				Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "Park it", Consequence: "later", Then: ThenPark}},
				Pick:    "A", Why: "w"}}}
		}, "only the planner's questions park a bead"},
		{"hand-up", "changes", Worktree{Head: "s1", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.HandUp = true
			*r = Implement{Outcome: Outcome{Kind: OutcomeAdvanced, Advanced: "the lock order spans three packages"}}
		}, ""},
		{"hand-up not allowed", "new", moved, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAdvanced, Advanced: "hard"}}
		}, "does not allow a hand-up"},
		{"hand-up with uncommitted work", "new", Worktree{Head: "s0", Clean: false}, func(in *ImplementInput, r *Implement) {
			in.HandUp = true
			*r = Implement{Outcome: Outcome{Kind: OutcomeAdvanced, Advanced: "hard"}}
		}, "commit or discard"},
		{"reshape", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeReshape, Reshape: "store/sqlite.go was replaced by store/jsonfile.go"}}
		}, ""},
		{"reshape with open PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeReshape, Reshape: "stale"}}
		}, "PR #7 is open"},
		{"already-done with commit", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAlreadyDone, AlreadyDone: "commit 0de3360 already adds --limit"}}
		}, ""},
		{"already-done with file and line", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAlreadyDone, AlreadyDone: "cli/flags.go:12 already parses --limit"}}
		}, ""},
		{"already-done with open PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAlreadyDone, AlreadyDone: "cli/flags.go:12"}}
		}, "PR #7 is open"},
		{"bug done with reproduction", "new", moved, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "bug"
			r.Reproduced = "TestLimit fails on main (got 20 rows, want 5) and passes at the head"
		}, ""},
		{"bug done without reproduction", "new", moved, func(in *ImplementInput, _ *Implement) { in.Bead.Type = "bug" }, "/reproduced: this bead is a bug"},
		{"bug done in changes mode without reproduction", "changes", moved, func(in *ImplementInput, _ *Implement) { in.Bead.Type = "bug" }, "/reproduced: this bead is a bug"},
		{"task done without reproduction", "new", moved, func(in *ImplementInput, _ *Implement) { in.Bead.Type = "task" }, ""},
		{"cannot-reproduce on a bug", "new", Worktree{Head: "s0", Clean: true}, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "bug"
			*r = Implement{Outcome: Outcome{Kind: OutcomeCannotReproduce, CannotReproduce: "followed the steps on main at s0; the list paginates"}}
		}, ""},
		{"cannot-reproduce on a task", "new", Worktree{Head: "s0", Clean: true}, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "task"
			*r = Implement{Outcome: Outcome{Kind: OutcomeCannotReproduce, CannotReproduce: "tried"}}
		}, "only for a bead of type bug"},
		{"cannot-reproduce with open PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "bug"
			*r = Implement{Outcome: Outcome{Kind: OutcomeCannotReproduce, CannotReproduce: "tried"}}
		}, "PR #7 is open"},
		{"duplicate discovered", "new", moved, func(_ *ImplementInput, r *Implement) {
			r.Discovered = []BeadSpec{{Title: "Fix X"}, {Title: "fix x"}}
		}, "listed twice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := implementInput(c.mode)
			r := done(in, c.wt.Head)
			c.edit(&in, &r)
			err := r.Check(in, c.wt)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestImplementBriefUnpushedCommits(t *testing.T) {
	const line = "The worktree has commits the PR"
	cases := []struct {
		name string
		edit func(*ImplementInput)
		want []string // the line's parts, in order; none: no such line
	}{
		{"start is the PR head", func(*ImplementInput) {}, nil},
		{"start is ahead of the PR", func(in *ImplementInput) { in.PR.Head = "p0" },
			[]string{line + " (at p0) lacks, from an earlier round", "A done result pushes them"}},
		{"no PR", func(in *ImplementInput) { in.PR = nil }, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := implementInput("changes")
			c.edit(&in)
			brief := in.Brief()
			if c.want == nil {
				if strings.Contains(brief, line) {
					t.Errorf("brief says the worktree is ahead of the PR:\n%s", brief)
				}
				return
			}
			rest := brief
			for _, w := range c.want {
				i := strings.Index(rest, w)
				if i < 0 {
					t.Fatalf("brief lacks %q after the earlier parts:\n%s", w, brief)
				}
				rest = rest[i+len(w):]
			}
		})
	}
}

func TestImplementBriefStoppedModel(t *testing.T) {
	const needle = "was stopped before it finished"
	cases := []struct {
		name  string
		mode  string
		model string
		want  []string // parts that must appear on one line; nil: no such line
	}{
		{"no stopped run", "new", "", nil},
		{"whitespace stopped model", "new", "  \t\n ", nil},
		{"new run took over", "new", "claude:claude-sonnet-5-5",
			[]string{"A run on claude:claude-sonnet-5-5 was stopped before it finished", "commits", "edits", "in the worktree"}},
		{"changes run took over", "changes", "agy:gemini-4",
			[]string{"A run on agy:gemini-4 was stopped before it finished", "commits", "edits", "in the worktree"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := implementInput(c.mode)
			in.StoppedModel = c.model
			brief := in.Brief()
			if strings.Contains(brief, "usage limit") {
				t.Errorf("brief mentions usage limit:\n%s", brief)
			}
			var matches []string
			for _, ln := range strings.Split(brief, "\n") {
				if strings.Contains(ln, needle) {
					matches = append(matches, ln)
				}
			}
			if c.want == nil {
				if len(matches) > 0 {
					t.Errorf("brief has stopped-run line(s) %q:\n%s", matches, brief)
				}
				return
			}
			if len(matches) != 1 {
				t.Fatalf("got %d stopped-run lines (%q), want 1:\n%s", len(matches), matches, brief)
			}
			rest := matches[0]
			for _, w := range c.want {
				i := strings.Index(rest, w)
				if i < 0 {
					t.Fatalf("line %q lacks %q after the earlier parts", matches[0], w)
				}
				rest = rest[i+len(w):]
			}
		})
	}
}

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

func TestImplementBriefKnownFailures(t *testing.T) {
	const head = "## Known failures"
	cases := []struct {
		name  string
		red   []string
		known []InFlightBead
		want  []string // "": no section
	}{
		{"none", nil, nil, nil},
		{"main red and beads", []string{"test", "lint"}, []InFlightBead{{ID: "b-7", Title: "Fix the sign-in test", Urgent: "yes"}},
			[]string{"Red on main when the dispatcher last read its checks: test, lint.", "Open beads rated urgent:", "- b-7: Fix the sign-in test\n"}},
		{"only beads", nil, []InFlightBead{{ID: "b-8", Title: "Unblock deploys", Urgent: "yes"}},
			[]string{"- b-8: Unblock deploys\n"}},
		{"only main red", []string{"test"}, nil, []string{"Red on main when the dispatcher last read its checks: test."}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := implementInput("new")
			in.MainRed, in.Known = c.red, c.known
			brief := in.Brief()
			if len(c.want) == 0 {
				if strings.Contains(brief, head) {
					t.Errorf("brief has a known failures section:\n%s", brief)
				}
				return
			}
			for _, w := range append([]string{head}, c.want...) {
				if !strings.Contains(brief, w) {
					t.Errorf("brief lacks %q:\n%s", w, brief)
				}
			}
		})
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

func TestReplaceSection(t *testing.T) {
	cases := []struct{ name, md, want string }{
		{"middle", "a\n\n## Checks\nold\n\n## Notes\nn\n", "a\n\n## Checks\nnew\n\n## Notes\nn\n"},
		{"last", "a\n\n## Checks\nold\n", "a\n\n## Checks\nnew\n"},
		{"absent", "a\n", "a\n\n## Checks\nnew\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ReplaceSection(c.md, "Checks", "new"); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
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

func TestImplementBriefUpdateFromBase(t *testing.T) {
	const head = "## Update from main"
	cases := []struct {
		name   string
		failed bool
		merge  string
		want   string // a part of the section; "": no section
	}{
		{"CI failure, base up to date", true, "", ""},
		{"CI failure, base merged cleanly", true, "clean", "main had moved on since the checks above ran"},
		{"CI failure, base merge conflicts", true, "conflicts", "stopped on conflicts"},
		{"conflict on GitHub, merged cleanly", false, "clean", "The branch conflicted with main on GitHub"},
		{"conflict on GitHub, conflicts", false, "conflicts", "stopped on conflicts"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := implementInput("changes")
			in.Items, in.Merge = nil, c.merge
			if c.failed {
				in.Failed = []CIFailed{{Check: "test"}}
			}
			brief := in.Brief()
			if c.want == "" {
				if strings.Contains(brief, head) {
					t.Errorf("brief has an update section:\n%s", brief)
				}
				return
			}
			if !strings.Contains(brief, head) || !strings.Contains(brief, c.want) {
				t.Errorf("brief lacks %q under %q:\n%s", c.want, head, brief)
			}
		})
	}
}

func TestBriefBeadType(t *testing.T) {
	briefs := map[string]func(Bead) string{
		"implement": func(b Bead) string { return ImplementInput{Mode: ModeNew, Bead: b}.Brief() },
		"review":    func(b Bead) string { return ReviewInput{Bead: b}.Brief() },
	}
	for name, brief := range briefs {
		t.Run(name, func(t *testing.T) {
			if b := brief(Bead{ID: "b-1", Type: "bug"}); !strings.Contains(b, "- Bead type: bug.\n") {
				t.Errorf("a bug's brief does not say so:\n%s", b)
			}
			if b := brief(Bead{ID: "b-1"}); strings.Contains(b, "Bead type") {
				t.Errorf("no type, but the brief names one:\n%s", b)
			}
		})
	}
}

// The commit that introduced a bug is optional on a discovered bead and on
// a review's follow-up, and is a sha when given.
func TestCommitOptional(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		ok          bool
	}{
		{"left out", ``, true},
		{"empty", `,"commit":""`, true},
		{"short sha", `,"commit":"abcdef1"`, true},
		{"full sha", `,"commit":"0123456789abcdef0123456789abcdef01234567"`, true},
		{"not a sha", `,"commit":"HEAD~1"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := `{"title":"T","type":"bug","priority":2,"description":"D","criteria":[],"design":""` + tc.field + `}`
			if _, err := schema.Decode[BeadSpec]([]byte(spec)); (err == nil) != tc.ok {
				t.Errorf("BeadSpec: err %v, want ok %v", err, tc.ok)
			}
		})
	}
}

func TestImplementOutcomeSchema(t *testing.T) {
	cases := []struct {
		name    string
		outcome string
		want    string // part of the error; "" for none
	}{
		{"done", `{"kind":"done"}`, ""},
		{"done failing as the base does", `{"kind":"done","base_fails":"TestLogin fails the same on main"}`, ""},
		{"flaky", `{"kind":"flaky","flaky":{"checks":["test"],"on_base":[],"evidence":"red on main"}}`, ""},
		{"advanced", `{"kind":"advanced","advanced":"the lock order spans packages"}`, ""},
		{"reshape", `{"kind":"reshape","reshape":"sqlite.go is gone"}`, ""},
		{"already-done", `{"kind":"already-done","already_done":"cli/flags.go:12"}`, ""},
		{"cannot-reproduce", `{"kind":"cannot-reproduce","cannot_reproduce":"followed the steps"}`, ""},
		{"no kind", `{"advanced":"hard"}`, "kind"},
		{"unknown kind", `{"kind":"finished"}`, "one of its kinds"},
		{"kind without its field", `{"kind":"reshape"}`, "reshape"},
		{"blank field", `{"kind":"already-done","already_done":"  "}`, "already_done"},
		{"escalate without question", `{"kind":"escalate"}`, "question"},
		{"another kind's field", `{"kind":"done","advanced":"hard"}`, "advanced"},
		{"base failures on an escalation", `{"kind":"advanced","advanced":"hard","base_fails":"TestLogin"}`, "base_fails"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"outcome":` + tc.outcome + `,"title":"","summary":"","criteria":[],"derived":[],"choices":[],"answers":[],"tested":"","discovered":[],"notes":""}`
			_, err := schema.Decode[Implement]([]byte(raw))
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("got %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// TestOutcomeVariantsDecode checks every field a variant's schema allows has
// an Outcome field of the same json name and type, or a pointer to it, so
// json decoding keeps it.
func TestOutcomeVariantsDecode(t *testing.T) {
	outcome := map[string]reflect.Type{}
	ot := reflect.TypeFor[Outcome]()
	for i := range ot.NumField() {
		f := ot.Field(i)
		outcome[jsonName(f)] = f.Type
	}
	kinds := []string{OutcomeDone, OutcomeFlaky, OutcomeEscalate, OutcomeAdvanced,
		OutcomeReshape, OutcomeAlreadyDone, OutcomeCannotReproduce}
	for _, v := range outcomeVariants {
		t.Run(v.Tag, func(t *testing.T) {
			if !slices.Contains(kinds, v.Tag) {
				t.Errorf("tag %q is not an Outcome constant", v.Tag)
			}
			for i := range v.Fields.NumField() {
				f := v.Fields.Field(i)
				name := jsonName(f)
				got, ok := outcome[name]
				switch {
				case !ok:
					t.Errorf("%s.%s: Outcome has no %q field", v.Fields.Name(), f.Name, name)
				case got != f.Type && (got.Kind() != reflect.Pointer || got.Elem() != f.Type):
					t.Errorf("%s.%s: Outcome's %q is %s, want %s", v.Fields.Name(), f.Name, name, got, f.Type)
				}
			}
		})
	}
}

// jsonName is the name encoding/json gives the field.
func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" {
		return f.Name
	}
	return name
}
