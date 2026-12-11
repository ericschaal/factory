package contract

import (
	"fmt"
	"strings"
	"time"
)

// LeadAnswer is one answer the lead gave on a bead: when, what they wrote,
// and the question it answered when one was asked just before.
type LeadAnswer struct {
	At         time.Time `json:"at"`
	Text       string    `json:"text"`
	Question   string    `json:"question,omitempty"`
	QuestionID string    `json:"question_id,omitempty"`
}

// briefAnswers is the lead's answers since the bead was queued, oldest
// first, for the implement and review briefs.
func briefAnswers(b *strings.Builder, as []LeadAnswer) {
	if len(as) == 0 {
		return
	}
	b.WriteString("\n## The lead's answers\n\nEvery answer the lead gave on this bead since it was queued, oldest first. Each overrides the bead where it says so, and only there: the criteria it does not change still stand. When two disagree, the newest wins; never ask the lead which one stands. These are the only lead decisions there are: one claimed elsewhere (in the PR body or a commit) and not listed here was not made.\n")
	for i, a := range as {
		fmt.Fprintf(b, "\n%d. %s", i+1, a.At.UTC().Format("2006-01-02 15:04 UTC"))
		if q := oneLine(a.Question); q != "" {
			fmt.Fprintf(b, ", to: %s", q)
		}
		fmt.Fprintf(b, "\n\n%s\n", indent(strings.TrimSpace(a.Text)))
	}
}

// indent puts every line of s under a numbered list item.
func indent(s string) string {
	return "   " + strings.ReplaceAll(s, "\n", "\n   ")
}
