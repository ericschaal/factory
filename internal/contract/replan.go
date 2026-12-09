package contract

import (
	"fmt"
	"strings"
	"time"
)

// ReplanInput is what the dispatcher's planner reads to replan one Backlog
// bead with the lead's answers to its questions, with nobody to talk to.
// Its result is a Plan, held to the bead by Plan.ReplanScope.
type ReplanInput struct {
	ID, Title, Type string
	Priority        int
	Labels          []string
	Description     string
	Design          string
	Criteria        string
	// Questions are the ones the lead answered, as the planner asked them.
	Questions []Question
	// Answer is the lead's answers and note (pipeline.ReplanAnswer).
	Answer string
	// Round counts the times the lead has sent answers, this one included.
	Round int
	// Epic is the bead's epic, "" for none, and Siblings the other beads in
	// it, each "id — title", with " (closed)" on closed ones.
	Epic     string
	Siblings []string
	// Children are the bead's own children, written as Siblings are.
	Children []string
	// Limit is the run's time limit; 0 for none.
	Limit time.Duration
}

// MaxPlanRounds is how many times the planner asks the lead about one bead
// before it files what it can.
const MaxPlanRounds = 2

// Brief is the input as the planner reads it.
func (in ReplanInput) Brief() string {
	var b strings.Builder
	answer := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.Answer), "The lead's answers for the planner:"))
	switch {
	case answer == "":
		fmt.Fprintf(&b, "# Plan %s\n\nThis bead was sent to you to plan, with nothing from the lead. Make it ready if the repo settles it, else ask the lead only what blocks it. If there is nothing to build, ask whether to close it, with an option that closes it.\n", in.ID)
	case in.Round >= MaxPlanRounds:
		fmt.Fprintf(&b, "# Replan %s\n\nThe lead answered your questions on the board, round %d of %d. ", in.ID, in.Round, MaxPlanRounds)
		b.WriteString("This is the last round: make it ready if you can, else file it with only the questions that truly block it.\n")
	default:
		fmt.Fprintf(&b, "# Replan %s\n\nThe lead answered your questions on the board, round %d of %d. ", in.ID, in.Round, MaxPlanRounds)
		b.WriteString("Make it ready if the answers settle it, else ask what is still open.\n")
	}
	if l := limitLine(in.Limit, "A run that reaches it is stopped, and nothing is filed."); l != "" {
		b.WriteString("\n" + l)
	}
	fmt.Fprintf(&b, "\n## %s — %s\n\n%s, P%d", in.ID, in.Title, in.Type, in.Priority)
	if len(in.Labels) > 0 {
		fmt.Fprintf(&b, ", labels: %s", strings.Join(in.Labels, " "))
	}
	b.WriteString("\n")
	for _, part := range [][2]string{{"Description", WithoutQuestions(in.Description)}, {"Design", in.Design}, {"Criteria", in.Criteria}} {
		if t := strings.TrimSpace(part[1]); t != "" {
			fmt.Fprintf(&b, "\n%s:\n%s\n", part[0], t)
		}
	}
	if len(in.Questions) > 0 {
		b.WriteString("\n## Your questions\n")
		for i, q := range in.Questions {
			fmt.Fprintf(&b, "\n%d. %s", i+1, q.Text())
		}
	}
	if answer != "" {
		fmt.Fprintf(&b, "\n## The lead's answers\n\n%s\n", answer)
	}
	if in.Epic != "" {
		fmt.Fprintf(&b, "\n## Its epic: %s\n", in.Epic)
		for _, s := range in.Siblings {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}
	if len(in.Children) > 0 {
		b.WriteString("\n## Its children, already filed\n")
		for _, c := range in.Children {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	return b.String()
}
