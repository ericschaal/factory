package pipeline

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// ReplanNow holds the conditions for starting a replan in one repo.
type ReplanNow struct {
	Paused   bool
	FreeSlot bool
	Planning bool
}

// Possible reports whether to look for a waiting bead.
func (n ReplanNow) Possible() bool {
	return !n.Paused && n.FreeSlot && !n.Planning
}

// NextReplan returns the next eligible bead, if any, without changing waiting.
// The lead's sends take precedence over refinement's, oldest first within each.
func NextReplan(waiting []beadtype.Bead) (beadtype.Bead, bool) {
	eligible := slices.DeleteFunc(slices.Clone(waiting), func(b beadtype.Bead) bool { return b.Has(PlanEditPending) })
	if len(eligible) == 0 {
		return beadtype.Bead{}, false
	}
	return slices.MinFunc(eligible, func(a, b beadtype.Bead) int {
		if c := cmp.Compare(btoi(a.Has(RefineSent)), btoi(b.Has(RefineSent))); c != 0 {
			return c
		}
		return a.UpdatedAt.Compare(b.UpdatedAt)
	}), true
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Replannable says why the lead cannot send bead b's planner answers, nil
// when they can: only a Backlog bead nobody holds, and not an epic, which
// is planned through its beads.
func Replannable(b *beadtype.Bead) error {
	switch {
	case b.Has(PlanEditPending):
		return errPlanEditPending
	case b.Type == "epic":
		return errors.New("an epic is planned through its beads")
	case b.Status == beadtype.StatusClosed:
		return errors.New("it is closed")
	case b.Stage() != "":
		return errors.New("it is queued or being built; only dropping it is left")
	case b.Assignee != "":
		return fmt.Errorf("%s holds it", b.Assignee)
	case b.Has(beadtype.Replan):
		return errors.New("the planner is replanning it already")
	}
	return nil
}

// LeadAnswer is the lead's answer to one of the planner's questions: "ok"
// for the recommendation, an option's letter, or their own words.
type LeadAnswer struct {
	Choice string `json:"choice"`
	Text   string `json:"text"`
}

// ReplanAnswer renders the lead's answers to the planner's questions qs,
// in order, and their note, as the planner reads them. An answer may be
// left out (no choice, no words), but not all of them with no note, unless
// the planner asked nothing: then it is "", and the lead only sends the
// bead to the planner.
func ReplanAnswer(qs []contract.Question, as []LeadAnswer, note string) (string, error) {
	if len(as) > len(qs) {
		return "", fmt.Errorf("%d answers to %d questions; look again", len(as), len(qs))
	}
	var b strings.Builder
	for i, a := range as {
		q := qs[i]
		var ans string
		switch t := strings.TrimSpace(a.Text); {
		case a.Choice == "ok":
			o, _ := q.Choice(q.Pick)
			ans = "OK, as you recommend: " + o.Choice
		case a.Choice != "":
			o, ok := q.Choice(a.Choice)
			if !ok {
				return "", fmt.Errorf("question %d has no option %s", i+1, a.Choice)
			}
			ans = a.Choice + ") " + o.Choice
		case t != "":
			ans = t
		default:
			continue
		}
		fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, strings.Join(strings.Fields(q.Ask), " "), ans)
	}
	if n := strings.TrimSpace(note); n != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(n + "\n")
	}
	switch {
	case b.Len() == 0 && len(qs) == 0:
		return "", nil
	case b.Len() == 0:
		return "", errors.New("answer a question or say what to change")
	}
	return "The lead's answers for the planner:\n\n" + b.String(), nil
}

// Send is what the lead's send on a Backlog bead does.
type Send struct {
	// Then is "" to send the bead to the planner, with Answer (which may be
	// "": plan it with nothing new), or contract.ThenPark or ThenClose, done
	// at once, with no planner round.
	Then   string
	Answer string
	// Retry reuses the kept answer. Sending it as new text would count another round.
	Retry bool
	// Why is the option that sets it for later or closes it, in the lead's
	// words.
	Why string
}

// PlanSend decides how to handle the lead's answers and note for a Backlog bead.
func PlanSend(s State, as []LeadAnswer, note string) (Send, error) {
	if len(as) == 0 && strings.TrimSpace(note) == "" && s.ReplanFailed != "" && s.Answer != "" {
		return Send{Retry: true}, nil
	}
	qs := s.Planning
	var send Send
	for i, a := range as {
		if i >= len(qs) {
			break
		}
		letter := a.Choice
		if letter == "ok" {
			letter = qs[i].Pick
		}
		o, ok := qs[i].Choice(letter)
		if !ok || o.Then == "" || send.Then == contract.ThenClose {
			continue
		}
		send.Then, send.Why = o.Then, o.Choice
	}
	if send.Then != "" {
		return send, nil
	}
	text, err := ReplanAnswer(qs, as, note)
	if err != nil {
		return Send{}, err
	}
	if text != "" && s.PlanRounds >= contract.MaxPlanRounds {
		return Send{}, fmt.Errorf("the planner has asked %d times already; say not now, drop it, or plan it with the planner in your terminal", s.PlanRounds)
	}
	return Send{Answer: text}, nil
}

// Family is bead b's epic, the other beads in it and b's own children,
// found among all, as the replan brief lists them.
func Family(b *beadtype.Bead, all []beadtype.Bead) (epic string, siblings, children []string) {
	for _, o := range all {
		switch {
		case o.ID == b.ID:
		case b.Parent != "" && o.ID == b.Parent:
			epic = o.ID + " — " + o.Title
		case b.Parent != "" && o.Parent == b.Parent:
			siblings = append(siblings, listed(o))
		case o.Parent == b.ID:
			children = append(children, listed(o))
		}
	}
	return epic, siblings, children
}

// listed is bead o as the replan brief lists it.
func listed(o beadtype.Bead) string {
	if o.Status == beadtype.StatusClosed {
		return o.ID + " — " + o.Title + " (closed)"
	}
	return o.ID + " — " + o.Title
}

// ReplanOutcome is how a finished replan is recorded.
type ReplanOutcome struct {
	Detail string
	Stop   events.StopCause
	// RecordFailure puts the failure on the bead, for the lead to send it
	// again. Without it a replan that did not finish stays marked and restarts.
	RecordFailure bool
}

// EndReplan decides how to record a replan that failed with failure ("" when
// it applied its plan), given whether it hit a usage limit and whether the
// dispatcher is shutting down.
func EndReplan(failure string, limited, canceled bool) ReplanOutcome {
	switch {
	case limited:
		return ReplanOutcome{Detail: "usage limit", Stop: events.StopUsageLimit}
	case failure == "":
		return ReplanOutcome{Detail: "replanned"}
	case canceled:
		return ReplanOutcome{Detail: "interrupted", Stop: events.StopInterrupted}
	}
	return ReplanOutcome{Detail: "failed: " + OneLine(failure, 200), RecordFailure: true}
}

// PlannerSince is when the planner started on the lead's latest answers,
// from a bead's events oldest first; zero when it has not started, or has
// ended.
func PlannerSince(evs []Entry) time.Time {
	var since time.Time
	for _, e := range evs {
		switch e.What {
		case events.ReplanStarted:
			since = e.Time
		case events.ReplanAsked, events.ReplanEnded:
			since = time.Time{}
		}
	}
	return since
}
