package contract

import (
	"fmt"
	"regexp"
	"strings"
)

// Brief is a repo's product brief: what the repo is for and the goals it is
// working toward, the focus first. The lead sets it by talking to the
// product owner, which writes it through the door; refinement reads it to
// rate beads and to keep its ideas in bounds. It is kept with the repo's
// beads, not in its tree, so no pull request can change it. The zero Brief
// is a repo with none: severity alone rates its beads, and refinement files
// no ideas.
type Brief struct {
	Purpose string `json:"purpose" desc:"What the repo is for and who it serves, in a few sentences; empty for none."`
	Goals   []Goal `json:"goals" desc:"What the repo is working toward, the focus goal first and the rest in order; at most 5, and empty for none. Reordering is how the lead changes the focus."`
}

// Goal is one goal of a brief.
type Goal struct {
	ID   string `json:"id" pattern:"^[a-z0-9][a-z0-9-]*$" desc:"A short name in lower case with hyphens, such as faster-builds. It never changes once set: beads name their goal by it."`
	Goal string `json:"goal" min:"1" desc:"What the goal is, in one sentence."`
	Done string `json:"done" min:"1" desc:"How to tell it is done, in one sentence a person can check."`
}

// MaxGoals is how many goals a brief may hold, so the focus means something.
const MaxGoals = 5

// maxPurpose bounds the purpose, which every refinement round reads.
const maxPurpose = 4000

var goalID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// GoalIDs are the goals' ids, the focus first.
func (b Brief) GoalIDs() []string {
	ids := make([]string, len(b.Goals))
	for i, g := range b.Goals {
		ids[i] = g.ID
	}
	return ids
}

// Empty reports whether the brief says nothing.
func (b Brief) Empty() bool { return strings.TrimSpace(b.Purpose) == "" && len(b.Goals) == 0 }

// Check says what is wrong with the brief, all of it at once; nil when it is
// fine to store.
func (b Brief) Check() error {
	var errs []string
	add := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	if n := len(b.Purpose); n > maxPurpose {
		add("/purpose: %d characters, at most %d", n, maxPurpose)
	}
	if len(b.Goals) > MaxGoals {
		add("/goals: %d goals, at most %d; fold or drop some", len(b.Goals), MaxGoals)
	}
	seen := map[string]bool{}
	for i, g := range b.Goals {
		at := fmt.Sprintf("/goals/%d", i)
		if !goalID.MatchString(g.ID) {
			add("%s/id: %q is not lower case with hyphens, such as faster-builds", at, g.ID)
		}
		if seen[g.ID] {
			add("%s/id: %q is used twice", at, g.ID)
		}
		seen[g.ID] = true
		if strings.TrimSpace(g.Goal) == "" {
			add("%s/goal: empty", at)
		}
		if strings.TrimSpace(g.Done) == "" {
			add("%s/done: empty; say how a person can tell the goal is done", at)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}

// Render is the brief as refinement and the planner read it.
func (b Brief) Render() string {
	if b.Empty() {
		return "There is no product brief: rate beads by severity alone, and file no ideas.\n"
	}
	var s strings.Builder
	if p := strings.TrimSpace(b.Purpose); p != "" {
		s.WriteString(p + "\n\n")
	}
	if len(b.Goals) == 0 {
		s.WriteString("No goals are set.\n")
	}
	for i, g := range b.Goals {
		label := "Goal"
		if i == 0 {
			label = "Focus goal"
		}
		fmt.Fprintf(&s, "- %s `%s`: %s Done when: %s\n", label, g.ID, strings.TrimSpace(g.Goal), strings.TrimSpace(g.Done))
	}
	return s.String()
}
