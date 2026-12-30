package contract

import (
	"strings"
	"testing"
)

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
