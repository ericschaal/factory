package pipeline

import (
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// AnswerHistory is the lead's answers on a bead since it last joined the
// queue, oldest first, from its events evs (oldest first). An answered event
// carries the answer in full; one logged before it did has only its line.
// Each answer names the question asked last before it, if any was asked
// since the answer before.
func AnswerHistory(evs []events.Event) []contract.LeadAnswer {
	start := 0
	for i, e := range evs {
		if e.Event == events.BeadSelected || e.Event == events.BeadQueued {
			start = i + 1
		}
	}
	var (
		out      []contract.LeadAnswer
		question string
	)
	for _, e := range evs[start:] {
		switch e.Event {
		case events.Escalated:
			question = e.Detail
		case events.Answered:
			text := e.Text
			if text == "" {
				text = e.Detail
			}
			out = append(out, contract.LeadAnswer{At: e.Time, Text: text, Question: question})
			question = ""
		case events.AnswerVoided:
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		}
	}
	return out
}
