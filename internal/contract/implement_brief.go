package contract

import (
	"fmt"
	"strings"
)

// Brief renders the input as the implement run reads it.
func (in ImplementInput) Brief() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Implement brief: %s — %s\n\n", in.Bead.ID, in.Bead.Title)
	in.briefSetting(&b)
	in.briefBead(&b)
	in.briefChanges(&b)
	in.briefMerge(&b)
	in.briefKnown(&b)
	in.briefNotes(&b)
	return b.String()
}

// briefSetting is the brief's list of where and how the run works.
func (in ImplementInput) briefSetting(b *strings.Builder) {
	fmt.Fprintf(b, "- Mode: %s.\n", in.Mode)
	if in.Bead.Type != "" {
		fmt.Fprintf(b, "- Bead type: %s.\n", in.Bead.Type)
	}
	fmt.Fprintf(b, "- Worktree: %s, your own clone of the repository, on branch %s (base %s), at %s. Work only there, and commit there: the dispatcher takes the branch from it.\n", in.Worktree, in.Branch, in.Base, in.Start)
	if m := oneLine(in.StoppedModel); m != "" {
		fmt.Fprintf(b, "- A run on %s was stopped before it finished; its commits and uncommitted edits are in the worktree. Check them (`git status`, `git log`) rather than starting over.\n", m)
	}
	if in.PR != nil {
		fmt.Fprintf(b, "- PR #%d: %s. A done result replaces its body: describe the whole PR as it stands at the head you hand over.\n", in.PR.Number, in.PR.URL)
		if in.Start != in.PR.Head {
			fmt.Fprintf(b, "- The worktree has commits the PR (at %s) lacks, from an earlier round that stopped before handing them over. A done result pushes them: check them rather than redo them.\n", short(in.PR.Head))
		}
	} else {
		b.WriteString("- No PR yet: the dispatcher opens it from your result.\n")
	}
	if in.Test != "" {
		fmt.Fprintf(b, "- Test command: `%s`. It must pass at the head you hand over, or fail only the way it fails on the untouched base branch.\n", in.Test)
	} else {
		b.WriteString("- No test command is configured: run the checks the repo's docs give. They must pass at the head you hand over, or fail only the way they fail on the untouched base branch.\n")
	}
	if l := limitLine(in.Limit, "A run that reaches it is stopped, and the next run continues from what you left in the worktree."); l != "" {
		b.WriteString("- " + l)
	}
}

// briefBead is the bead and its criteria.
func (in ImplementInput) briefBead(b *strings.Builder) {
	fmt.Fprintf(b, "\n## Bead\n\n%s\n", strings.TrimSpace(in.Bead.Description))
	if d := strings.TrimSpace(in.Bead.Design); d != "" {
		fmt.Fprintf(b, "\n### Design (scope)\n\n%s\n", d)
	}
	if len(in.Criteria) == 0 {
		b.WriteString("\n## Acceptance criteria\n\nNone. Derive them, only when one reading is reasonable; otherwise escalate.\n")
	} else {
		b.WriteString("\n## Acceptance criteria\n\n")
		for _, c := range in.Criteria {
			fmt.Fprintf(b, "%d. %s\n", c.N, oneLine(c.Text))
		}
	}
}

// briefChanges is why a changes run runs: the review's items and failed CI.
func (in ImplementInput) briefChanges(b *strings.Builder) {
	if len(in.Items) > 0 {
		b.WriteString("\n## Review items to answer\n\nAn item already met at the start head needs no commit: answer it fixed and say where.\n\n")
		for _, it := range in.Items {
			w := ""
			if it.Where() != "" {
				w = it.Where() + " — "
			}
			fmt.Fprintf(b, "%d. [%s] %s%s → %s\n", it.N, it.Kind, w, oneLine(it.Problem), oneLine(it.Fix))
		}
	}
	if len(in.Failed) > 0 {
		b.WriteString("\n## CI failed at the PR head\n")
		for _, f := range in.Failed {
			fmt.Fprintf(b, "\n### %s\n%s\n", f.Check, f.Link)
			if l := strings.TrimSpace(f.Log); l != "" {
				fmt.Fprintf(b, "\n```\n%s\n```\n", l)
			}
		}
	}
}

// briefMerge is how the dispatcher's update from the base branch went.
func (in ImplementInput) briefMerge(b *strings.Builder) {
	switch {
	case in.Merge == "clean" && len(in.Failed) > 0:
		fmt.Fprintf(b, "\n## Update from %s\n\n%s had moved on since the checks above ran. The dispatcher merged origin/%s into the branch here without conflicts and committed it, so a failure that came from %s may be gone: run the tests first, fix what still fails, and return done, which pushes the merge and runs CI again.\n", in.Base, in.Base, in.Base, in.Base)
	case in.Merge == "clean":
		fmt.Fprintf(b, "\n## Update from %s\n\nThe branch conflicted with %s on GitHub. The dispatcher merged origin/%s into it here without conflicts: run the tests, fix what the merge broke, and commit.\n", in.Base, in.Base, in.Base)
	case in.Merge == "conflicts":
		fmt.Fprintf(b, "\n## Update from %s\n\nThe dispatcher started merging origin/%s into the branch; it stopped on conflicts (`git status`). Resolve them inside the bead's scope, commit the merge, and run the tests. No rebase, no force.\n", in.Base, in.Base)
	}
}

// briefKnown is what the factory already knows is broken: the checks red on
// the base branch and the open beads that own a breakage.
func (in ImplementInput) briefKnown(b *strings.Builder) {
	if len(in.MainRed) == 0 && len(in.Known) == 0 {
		return
	}
	b.WriteString("\n## Known failures\n\nA test that fails the same way on the untouched base branch is not yours to fix and not a question for the lead: show it fails there too, name the bead below that owns it (or put it in discovered when none does), state the gap in your result, and hand over.\n")
	if len(in.MainRed) > 0 {
		fmt.Fprintf(b, "\nRed on %s when the dispatcher last read its checks: %s.\n", in.Base, strings.Join(in.MainRed, ", "))
	}
	if len(in.Known) > 0 {
		b.WriteString("\nOpen beads rated urgent:\n\n")
		for _, k := range in.Known {
			fmt.Fprintf(b, "- %s: %s\n", k.ID, oneLine(k.Title))
		}
	}
}

// briefNotes are the hand-up, the lead's answer and the repo's rules.
func (in ImplementInput) briefNotes(b *strings.Builder) {
	if h := strings.TrimSpace(in.HandedUp); h != "" {
		fmt.Fprintf(b, "\n## Handed up\n\nThe run before you, on a default model, handed this bead up to the advanced models: %s\n", h)
	}
	if in.HandUp {
		b.WriteString("\n## Hand-up\n\nYou run on a default model. If the bead needs more reasoning than you can give it, return `advanced` once with the difficulty you found, as soon as it is clear; the next run starts on an advanced model in this worktree, with your commits.\n")
	}
	if a := strings.TrimSpace(in.Answer); a != "" {
		fmt.Fprintf(b, "\n## The lead's answer\n\nIt overrides your own reading of the bead.\n\n%s\n", a)
	}
	briefAnswers(b, in.Answers)
	if r := strings.TrimSpace(in.Rules); r != "" {
		fmt.Fprintf(b, "\n## AGENTS.md\n\n%s\n", r)
	}
}
