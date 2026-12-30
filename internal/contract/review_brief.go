package contract

import (
	"fmt"
	"strings"
)

// Brief renders the input as the review run reads it. The diffs are files
// next to it: pr.diff, and since.diff when the input names the last reviewed
// head.
func (in ReviewInput) Brief() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Review brief: %s — %s\n\n", in.Bead.ID, in.Bead.Title)
	fmt.Fprintf(&b, "- Round %d of %d.\n", in.Round, in.MaxRounds)
	if in.Bead.Type != "" {
		fmt.Fprintf(&b, "- Bead type: %s.\n", in.Bead.Type)
	}
	fmt.Fprintf(&b, "- PR #%d %q: %s\n", in.PR.Number, in.PR.Title, in.PR.URL)
	fmt.Fprintf(&b, "- Head under review: %s, on base %s. It is checked out in the working directory %s, on a branch of its own.\n", in.PR.Head, in.PR.Base, in.Worktree)
	fmt.Fprintf(&b, "- CI: every required check passed at the head (%s).\n", strings.Join(in.Checks, ", "))
	b.WriteString("- The PR's diff against its base is `pr.diff`, next to this brief.\n")
	switch {
	case in.LastReviewed != "":
		fmt.Fprintf(&b, "- Last reviewed head: %s. The PR's own changes since then are `since.diff` (a merge of %s is left out). Files: %s.\n",
			in.LastReviewed, in.PR.Base, list(in.ChangedSince))
	case in.anchored():
		b.WriteString("- Last reviewed head: unavailable, so you have only `pr.diff`, and every file the PR changes counts as changed since the last review.\n")
	}
	if in.From != "" {
		fmt.Fprintf(&b, "- Your CLI's built-in code review has reviewed the changes from %s to the head. Its report is `review-report`, next to this brief.\n", in.From)
	}
	if l := limitLine(in.Limit, "A review that reaches it is stopped and starts over in a fresh run."); l != "" {
		b.WriteString("- " + l)
	}
	fmt.Fprintf(&b, "\n## Bead\n\n%s\n", strings.TrimSpace(in.Bead.Description))
	if d := strings.TrimSpace(in.Bead.Design); d != "" {
		fmt.Fprintf(&b, "\n### Design (scope)\n\n%s\n", d)
	}
	switch {
	case len(in.Criteria) == 0:
		b.WriteString("\n## Acceptance criteria\n\nNone: neither the bead nor the PR lists any.\n")
	case in.Derived:
		b.WriteString("\n## Acceptance criteria (derived in the PR; the bead had none)\n\n")
	default:
		b.WriteString("\n## Acceptance criteria\n\n")
	}
	for _, c := range in.Criteria {
		fmt.Fprintf(&b, "%d. %s\n", c.N, oneLine(c.Text))
	}
	if len(in.Earlier) > 0 {
		b.WriteString("\n## Earlier items (still open after the last review)\n\n")
		for _, it := range in.Earlier {
			w := ""
			if it.Where() != "" {
				w = it.Where() + " — "
			}
			fmt.Fprintf(&b, "%d. [%s] %s%s → %s\n", it.N, it.Kind, w, oneLine(it.Problem), oneLine(it.Fix))
		}
	}
	if a := strings.TrimSpace(in.Answer); a != "" {
		fmt.Fprintf(&b, "\n## The lead's answer\n\n%s\n", a)
	}
	briefAnswers(&b, in.Answers)
	fmt.Fprintf(&b, "\n## Risks the lead allowed\n\n%s\n", list(in.Allowed))
	b.WriteString("\n## Product brief goal the bead serves\n\n")
	if g := in.Goal; g != nil {
		fmt.Fprintf(&b, "`%s`: %s Done when: %s\n", g.ID, strings.TrimSpace(g.Goal), strings.TrimSpace(g.Done))
	} else {
		b.WriteString("none\n")
	}
	if len(in.Covered) > 0 {
		b.WriteString("\nThe bead was shaped with these risks as covered by it; judge the diff, not this claim:\n")
		for _, l := range CoveredLines(in.Covered) {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	if r := strings.TrimSpace(in.Rules); r != "" {
		fmt.Fprintf(&b, "\n## AGENTS.md on %s\n\n%s\n", in.PR.Base, r)
	}
	fmt.Fprintf(&b, "\n## Files the PR changes\n\n%s\n", list(in.Changed))
	fmt.Fprintf(&b, "\n## PR description\n\n%s\n", strings.TrimSpace(in.PR.Body))
	return b.String()
}

func list(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}
