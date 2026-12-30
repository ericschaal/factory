package contract

import (
	"fmt"
	"slices"
	"strings"
)

// FlakyBody is the open PR's body with its Checks section saying which
// failed checks fail only the way the base branch's do, from a flaky
// result; "" when the result names none.
func (r Implement) FlakyBody(in ImplementInput) string {
	if in.PR == nil || r.Outcome.Flaky == nil || len(r.Outcome.Flaky.OnBase) == 0 {
		return ""
	}
	checks := fmt.Sprintf("CI at %s: %s fail only the way they fail on %s: %s", short(in.Start), strings.Join(r.Outcome.Flaky.OnBase, ", "), in.Base, oneLine(r.Outcome.Flaky.Evidence))
	return ReplaceSection(in.PR.Body, "Checks", checks)
}

// PRBody renders the PR body from a done result: a new run opens the PR with
// it, and a later run replaces the body with its own. The reviewer reads the
// "Derived acceptance criteria" section when the bead had none.
func (r Implement) PRBody(in ImplementInput, filed []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Bead: %s — %s\n\n%s\n", in.Bead.ID, in.Bead.Title, strings.TrimSpace(r.Summary))
	text := map[int]string{}
	for _, c := range in.Criteria {
		text[c.N] = c.Text
	}
	if len(r.Criteria) > 0 {
		b.WriteString("\n## Acceptance criteria\n")
		for _, e := range r.Criteria {
			fmt.Fprintf(&b, "- [x] %s — %s\n", oneLine(text[e.N]), oneLine(e.Evidence))
		}
	}
	if len(r.Derived) > 0 {
		b.WriteString("\n## Derived acceptance criteria\n")
		for _, d := range r.Derived {
			fmt.Fprintf(&b, "- [x] %s — %s\n", oneLine(d.Criterion), oneLine(d.Evidence))
		}
	}
	if rep := strings.TrimSpace(r.Reproduced); rep != "" {
		fmt.Fprintf(&b, "\n## Reproduction\n%s\n", rep)
	}
	if len(r.Choices) > 0 {
		b.WriteString("\n## Choices made\n")
		for _, c := range r.Choices {
			fmt.Fprintf(&b, "- %s\n", oneLine(c))
		}
	}
	if in.PR != nil { // the body is rewritten: keep the beads earlier runs filed
		var earlier []string
		for _, id := range strings.Split(Section(in.PR.Body, "Filed"), ",") {
			if id = strings.TrimSpace(id); id != "" && !slices.Contains(filed, id) {
				earlier = append(earlier, id)
			}
		}
		filed = append(earlier, filed...)
	}
	if len(filed) > 0 {
		fmt.Fprintf(&b, "\n## Filed\n%s\n", strings.Join(filed, ", "))
	}
	test := "The repo's checks"
	if in.Test != "" {
		test = "`" + in.Test + "`"
	}
	if bf := strings.TrimSpace(r.Outcome.BaseFails); bf != "" {
		fmt.Fprintf(&b, "\n## Checks\n%s: at %s, fails only the way it fails on %s: %s\n", test, short(r.Tested), in.Base, oneLine(bf))
	} else {
		fmt.Fprintf(&b, "\n## Checks\n%s: passed locally at %s\n", test, short(r.Tested))
	}
	if n := strings.TrimSpace(r.Notes); n != "" {
		fmt.Fprintf(&b, "\n## Notes\n%s\n", n)
	}
	return b.String()
}

// Reply renders the PR comment a changes run leaves: the review's items
// answered by number.
func (r Implement) Reply(marker string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Changes for the review** (head %s)\n\n%s\n", short(r.Tested), strings.TrimSpace(r.Summary))
	if len(r.Answers) > 0 {
		b.WriteString("\n")
		for _, a := range r.Answers {
			state := "fixed"
			if !a.Fixed {
				state = "not changed"
			}
			fmt.Fprintf(&b, "%d. %s — %s\n", a.N, state, oneLine(a.Note))
		}
	}
	if n := strings.TrimSpace(r.Notes); n != "" {
		fmt.Fprintf(&b, "\n%s\n", n)
	}
	fmt.Fprintf(&b, "\n%s\n", marker)
	return b.String()
}
