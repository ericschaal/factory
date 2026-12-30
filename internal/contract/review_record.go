package contract

import (
	"fmt"
	"strings"
)

// ReviewRecord is a review as the dispatcher applied it: the stored part of
// the review's run record, and what the GitHub review shows.
type ReviewRecord struct {
	Verdict  string           `json:"verdict"`
	Round    int              `json:"round"`
	Criteria []CriterionCheck `json:"criteria"`
	Earlier  []EarlierCheck   `json:"earlier,omitempty"`
	Items    []Item           `json:"items,omitempty"` // every open item, numbered
	Question *Question        `json:"question,omitempty"`
	Notes    string           `json:"notes,omitempty"`
	// Risks are what the reviewer found the change carries; NewRisks those of
	// them the bead was not allowed, which went to the lead.
	Risks    []string `json:"risks,omitempty"`
	NewRisks []string `json:"new_risks,omitempty"`
	// Covered are the risks of Risks the bead's goal covers, with the goal's
	// words the reviewer quoted.
	Covered []Covered `json:"covered,omitempty"`
}

// Reviewed reports whether the record holds a verdict.
func (rr ReviewRecord) Reviewed() bool {
	switch rr.Verdict {
	case "", VerdictNone:
		return false
	}
	return true
}

// Handoff is the record's short summary for the next run.
func (rr ReviewRecord) Handoff() string {
	switch rr.Verdict {
	case VerdictMerge:
		return "approved"
	case VerdictEscalate:
		if rr.Question != nil {
			return "escalated: " + oneLine(rr.Question.Proposal)
		}
		return "escalated"
	}
	var b strings.Builder
	for _, it := range rr.Items {
		w := it.Where()
		if w != "" {
			w += " — "
		}
		fmt.Fprintf(&b, "%d. %s%s → %s\n", it.N, w, oneLine(it.Problem), oneLine(it.Fix))
	}
	return strings.TrimSpace(b.String())
}

// Body renders the GitHub review. marker identifies the run, so a repeated
// apply does not post twice.
func (rr ReviewRecord) Body(in ReviewInput, marker string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Factory review: %s** (round %d)\nReviewed head: %s\n", strings.ToUpper(rr.Verdict), rr.Round, in.PR.Head)
	head := "Acceptance criteria"
	if in.Derived {
		head = "Acceptance criteria (derived in the PR)"
	}
	fmt.Fprintf(&b, "\n## %s\n", head)
	text := map[int]string{}
	for _, c := range in.Criteria {
		text[c.N] = c.Text
	}
	for _, c := range rr.Criteria {
		mark := " "
		if c.Met {
			mark = "x"
		}
		fmt.Fprintf(&b, "- [%s] %s — %s\n", mark, oneLine(text[c.N]), oneLine(c.Evidence))
	}
	if len(rr.Earlier) > 0 {
		b.WriteString("\n## Earlier items\n")
		for _, e := range rr.Earlier {
			state := "still open"
			if e.Fixed {
				state = "fixed"
			}
			fmt.Fprintf(&b, "- %d. %s — %s\n", e.N, state, oneLine(e.Note))
		}
	}
	if len(rr.Items) > 0 {
		b.WriteString("\n## Changes requested\n")
		for _, it := range rr.Items {
			w := ""
			if it.Where() != "" {
				w = "`" + it.Where() + "` — "
			}
			fmt.Fprintf(&b, "%d. %s%s → %s\n", it.N, w, oneLine(it.Problem), oneLine(it.Fix))
		}
	}
	if len(rr.Risks) > 0 {
		fmt.Fprintf(&b, "\n## Risks\n%s\n", strings.Join(rr.Risks, ", "))
		for _, l := range CoveredLines(rr.Covered) {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	if rr.Question != nil {
		fmt.Fprintf(&b, "\n## Question for the lead\n```\n%s\n```\n", rr.Question.Text())
	}
	if n := strings.TrimSpace(rr.Notes); n != "" {
		fmt.Fprintf(&b, "\n## Notes\n%s\n", n)
	}
	fmt.Fprintf(&b, "\n%s\n", marker)
	return b.String()
}
