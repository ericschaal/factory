package pipeline

import (
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// AnswerHistory is the lead's answers on a bead since it last joined the
// queue, oldest first, from its events evs (oldest first) and its comments
// notes. An answered event carries the answer cut to one line; the comment
// the same answer left gives it in full. That comment is written just before
// the event, so only a comment within AnswerLag of the event that the event
// summarizes counts, the nearest one if several do; without one, the event's
// line stands in. Each answer names the question asked last before it, if
// any was asked since the answer before.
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
			if i := answerNote(e, notes, used); i >= 0 {
				used[i], text = true, strings.TrimSpace(notes[i].Text)
			}
			out = append(out, contract.LeadAnswer{At: e.Time, Text: text, Question: question})
			question = ""
		}
	}
	return out
}

// AnswerLag is how far apart in time an answer's comment and its answered
// event may be.
const AnswerLag = time.Minute

// answerNote is the index of the comment unused that answered event e left,
// or -1 when none is close enough in time.
func answerNote(e events.Event, notes []beadtype.Note, used []bool) int {
	best, gap := -1, AnswerLag+1
	for i, n := range notes {
		d := e.Time.Sub(n.CreatedAt).Abs()
		if !used[i] && d <= AnswerLag && d < gap && summarizes(e.Detail, n.Text) {
			best, gap = i, d
		}
	}
	return best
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
