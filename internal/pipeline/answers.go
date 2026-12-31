package pipeline

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// CheckWaiting reports whether the lead can still answer b without loading its state.
func CheckWaiting(b *beadtype.Bead) error {
	if !b.Has(beadtype.NeedsHuman) || b.Status != beadtype.StatusBlocked {
		return fmt.Errorf("not waiting on you (status %s)", b.Status)
	}
	return nil
}

// CheckButton gives a stale question precedence over the bead's current status.
func CheckButton(b *beadtype.Bead, s State, qid string) error {
	if s.QuestionID() != qid {
		return errors.New("that question was already answered")
	}
	return CheckWaiting(b)
}

// CheckProposal guards actions that need the recorded question's contents.
func CheckProposal(s State) error {
	if s.Question == nil || s.Question.Proposal == "" {
		return errors.New("no question was recorded; reply with what to do")
	}
	return nil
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

// RecordLeadAnswer adds a committed answer to history already loaded into s.
// It associates the question text with the first answer to that question.
func RecordLeadAnswer(s State, text string, at time.Time) State {
	answer := contract.LeadAnswer{At: at, Text: text, QuestionID: s.QuestionID()}
	if s.Question != nil && (len(s.LeadAnswers) == 0 || s.LeadAnswers[len(s.LeadAnswers)-1].QuestionID != answer.QuestionID) {
		answer.Question = s.Question.Line()
	}
	s.LeadAnswers = append(slices.Clone(s.LeadAnswers), answer)
	return s
}
