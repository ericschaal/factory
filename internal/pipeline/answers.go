package pipeline

import (
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// BeginAnswerHistory starts the history for a new queue entry.
func BeginAnswerHistory(s State) State {
	s.Answers = []contract.LeadAnswer{}
	s.AnsweredQuestion = s.QuestionID()
	return s
}

// RecordLeadAnswer adds a decision to the current queue entry's history.
func RecordLeadAnswer(s State, text string, at time.Time) State {
	a := contract.LeadAnswer{At: at, Text: text}
	if q := s.Question; q != nil && q.ID != s.AnsweredQuestion {
		a.Question = q.Ask
		s.AnsweredQuestion = q.ID
	}
	s.V = StateVersion
	s.Answers = slices.Concat(s.Answers, []contract.LeadAnswer{a})
	return s
}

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
