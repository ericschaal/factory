package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/contract"
)

// ChoiceStep is what the lead's press of an option does to a bead waiting on
// them.
type ChoiceStep int

const (
	// ChoiceAnswer: the option is the whole answer; the bead goes back to
	// work with it.
	ChoiceAnswer ChoiceStep = iota
	// ChoiceNote: the lead acts first. The choice is kept as part of their
	// answer and the bead keeps waiting for them to answer again.
	ChoiceNote
	// ChoiceNoted: as ChoiceNote, but the choice is kept already.
	ChoiceNoted
	// ChoiceHold: the lead takes the bead over. It stays blocked, without
	// needs-human, so nothing runs on it until they move it on by hand.
	ChoiceHold
	// ChoiceClose: the lead closes the bead; the dispatcher drops it rather
	// than reopening it.
	ChoiceClose
)

// Choice is the lead's answer from a button and what it does.
type Choice struct {
	// Text is the answer, spelling the option out so a run's brief needs
	// nothing else.
	Text string
	Step ChoiceStep
	// Grants are the labels the answer adds to the bead
	// (contract.Option.Grant and Grants).
	Grants []string
	// To is the stage the answer moves the bead to (contract.Option.To).
	To string
	// Why is the option's choice text when Step is ChoiceClose.
	Why string
}

// Choose reads the lead's press on the latest question in s: "ok" for the
// recommended option, or an option's letter. ok is false when the question
// has no such option.
func Choose(s State, choice string) (c Choice, ok bool) {
	q := s.Question
	if q == nil {
		return Choice{}, false
	}
	var o contract.Option
	if choice == "ok" {
		c.Text = "OK: " + q.Proposal
		o, _ = q.Choice(q.Pick)
	} else {
		if o, ok = q.Choice(choice); !ok {
			return Choice{}, false
		}
		c.Text = "Go with " + choice + ": " + o.Choice + "."
	}
	if o.Grant != "" {
		c.Grants = append(c.Grants, o.Grant)
	}
	c.Grants, c.To = append(c.Grants, o.Grants...), o.To
	switch {
	case o.Then == contract.ThenClose:
		c.Step = ChoiceClose
		c.Why = o.Choice
	case o.Lead == contract.LeadTakes:
		c.Step = ChoiceHold
	case o.Lead == contract.LeadActs:
		c.Step = ChoiceNote
		if strings.Contains(s.Answer, c.Text) {
			c.Step = ChoiceNoted
		}
	}
	return c, true
}
