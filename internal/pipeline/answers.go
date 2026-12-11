package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// AnswerHistory is the lead's answers on a bead since it last joined the
// queue, oldest first, from its events evs (oldest first) and its comments
// notes (oldest first). An answered event carries the answer cut to one
// line; the comment the answer left gives it in full, and the event alone
// stands in when no comment matches. Each answer names the question asked
// last before it, if any was asked since the answer before.
func AnswerHistory(evs []events.Event, notes []beadtype.Note) []contract.LeadAnswer {
	start := 0
	for i, e := range evs {
		if e.Event == events.BeadSelected || e.Event == events.BeadQueued {
			start = i + 1
		}
	}
	var (
		out      []contract.LeadAnswer
		used     = make([]bool, len(notes))
		question string
	)
	for _, e := range evs[start:] {
		switch e.Event {
		case events.Escalated:
			question = e.Detail
		case events.Answered:
			text := e.Detail
			for i, n := range notes {
				if !used[i] && summarizes(e.Detail, n.Text) {
					used[i], text = true, strings.TrimSpace(n.Text)
					break
				}
			}
			out = append(out, contract.LeadAnswer{At: e.Time, Text: text, Question: question})
			question = ""
		}
	}
	return out
}

// summarizes reports whether line is text on one line, perhaps cut short
// with an ellipsis.
func summarizes(line, text string) bool {
	flat := strings.Join(strings.Fields(text), " ")
	if cut, ok := strings.CutSuffix(line, "…"); ok && cut != "" {
		return strings.HasPrefix(flat, cut)
	}
	return line != "" && flat == line
}
