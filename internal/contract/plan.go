package contract

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Plan is what the product owner files into the Backlog: new beads, beads
// changed in place, and an optional branch a bead adopts when the lead
// queues it. The product owner hands it to `factory beads apply`, which
// checks it whole before anything is written. Filing never queues.
type Plan struct {
	Beads []PlannedBead `json:"beads" desc:"The beads to file or change, in any order."`
	Adopt *Adopt        `json:"adopt,omitempty" desc:"Only to bring an existing branch into the pipeline when its bead is queued."`
	Notes string        `json:"notes" desc:"What you checked and reversible choices you made. May be empty."`
	Problem
}

// PlannedBead is one bead in a plan.
type PlannedBead struct {
	Key         string       `json:"key" pattern:"^[a-z0-9][a-z0-9-]*$" desc:"A short name for this bead within the plan; deps and parent refer to it."`
	ID          string       `json:"id" desc:"The id of an existing bead to change. Leave empty to file a new bead."`
	Title       string       `json:"title" min:"1" desc:"Says the change, not the area."`
	Type        string       `json:"type" enum:"task,bug,feature,chore,epic"`
	Description string       `json:"description" min:"1" desc:"Opens with a 'You get: …' line (the outcome for the lead) and a 'Watch out: …' line (the cost or risk in plain words, or 'nothing notable') for a developer who knows the project but not its internals, then a blank line and the detail. A bug has a '## Steps to Reproduce' section."`
	Criteria    []string     `json:"criteria" desc:"Acceptance criteria, each checkable yes or no by reading the diff, running a command or using the product, including the test that proves the change."`
	Design      string       `json:"design" desc:"Likely files or modules, the approach if one is clearly right, and an 'Out of scope:' line."`
	Size        string       `json:"size" enum:"s,m,none" desc:"s: one focused change. m: a few files, still one PR. none: an epic."`
	Advanced    bool         `json:"advanced" desc:"True only for a bead a default model would likely get wrong (subtle concurrency, a data migration, security, an area that broke before), never for size alone: most beads are not. It runs on the advanced models. Say why in the design, on a line starting 'Advanced:'."`
	Priority    int          `json:"priority" min:"0" max:"4" desc:"Where it stands until refinement rates it, after which code computes it: 0 urgent (something broken or work blocked right now, with no way around it) while main is red; 1 urgent; 2 serves the product brief's focus goal; 3 serves another goal, or is a bug; 4 the rest."`
	Risks       Risks        `json:"risks,omitempty" desc:"Every risk the change needs the lead to allow, and only those. Queueing the bead allows exactly these; empty for none. A risk the served goal's own words ask for goes in covered instead."`
	Goal        string       `json:"goal,omitempty" pattern:"^([a-z0-9][a-z0-9-]*)?$" desc:"The id of the product brief goal the bead serves, when its covered risks quote that goal; empty otherwise. Refinement rates the bead."`
	Covered     CoveredRisks `json:"covered,omitempty"`
	Area        string       `json:"area" pattern:"^([a-z0-9-]+)?$" desc:"The part of the repo it touches, or empty."`
	Deps        []string     `json:"deps" desc:"Beads that must merge first: keys in this plan, or ids of existing beads."`
	Parent      string       `json:"parent" desc:"Its epic: a key in this plan or an existing id; empty for none."`
	Ready       bool         `json:"ready" desc:"It meets the whole bar, so the lead may queue it. False files it for more planning."`
	Questions   []Question   `json:"questions,omitempty" max:"5" desc:"Only on a bead that is not ready, and then at least one: what the lead must decide for it to be ready, each with your recommendation and two or three options. Ask them here, never in the description."`
}

// MaxQuestions is how many questions one bead may ask the lead at a time.
const MaxQuestions = 5

// Adopt brings a branch made outside the factory into the pipeline under one
// of the plan's beads.
type Adopt struct {
	Branch string `json:"branch" min:"1" desc:"The branch to adopt when the bead is queued; its open PR is kept, or one is opened."`
	Key    string `json:"key" min:"1" desc:"The plan bead that describes the change as it should be."`
}

// Existing is what bd knows about a bead a plan refers to.
type Existing struct {
	ID, Title, Status, Stage, Type, Assignee, Parent string
	// Replanning: the factory's planner is working on it for the lead.
	Replanning bool
}

// Order returns the plan's beads so that each comes after its parent and its
// deps within the plan. Check has ruled out cycles.
func (p Plan) Order() []PlannedBead {
	keys := map[string]PlannedBead{}
	for _, b := range p.Beads {
		keys[b.Key] = b
	}
	done := map[string]bool{}
	var out []PlannedBead
	var visit func(b PlannedBead)
	visit = func(b PlannedBead) {
		if done[b.Key] {
			return
		}
		done[b.Key] = true
		for _, ref := range append([]string{b.Parent}, b.Deps...) {
			if d, ok := keys[ref]; ok {
				visit(d)
			}
		}
		out = append(out, b)
	}
	for _, b := range p.Beads {
		visit(b)
	}
	return out
}

// Body is the bead's description as filed: the description, then its open
// questions, for people reading the bead in bd. A section of open questions
// already in the description is replaced, so changing never stacks them.
func (b PlannedBead) Body() string {
	d := strings.TrimSpace(WithoutQuestions(b.Description))
	if len(b.Questions) == 0 {
		return d
	}
	var s strings.Builder
	s.WriteString(d + "\n\n" + questionsHeading + "\n")
	for i, q := range b.Questions {
		fmt.Fprintf(&s, "\n%d. %s\n   %s\n", i+1, oneLine(q.Ask), oneLine(q.Proposal))
		for l, o := range q.Options {
			fmt.Fprintf(&s, "   %c) %s\n", 'A'+l, oneLine(o.Choice))
		}
	}
	return s.String()
}

const questionsHeading = "## Open questions"

// WithoutQuestions is description d without its section of open questions.
func WithoutQuestions(d string) string {
	i := strings.Index(d, questionsHeading)
	if i < 0 {
		return d
	}
	rest := d[i+len(questionsHeading):]
	if j := strings.Index(rest, "\n## "); j >= 0 {
		return d[:i] + rest[j+1:]
	}
	return d[:i]
}

// Acceptance renders the criteria as the bead's checklist.
func (b PlannedBead) Acceptance() string {
	var s strings.Builder
	for _, c := range b.Criteria {
		fmt.Fprintf(&s, "- [ ] %s\n", oneLine(c))
	}
	return s.String()
}

// Labels are the bead's size, tier and area.
func (b PlannedBead) Labels() []string {
	var out []string
	if b.Size == "s" || b.Size == "m" {
		out = append(out, "size:"+b.Size)
	}
	if b.Advanced {
		out = append(out, beadtype.TierAdvanced)
	}
	if b.Area != "" {
		out = append(out, "area:"+b.Area)
	}
	for _, r := range b.Risks {
		out = append(out, beadtype.RiskLabel(r))
	}
	if len(b.Covered) > 0 {
		out = append(append(out, beadtype.GoalPrefix+b.Goal), CoveredLabels(b.Covered)...)
	}
	return out
}

// Gate are the labels that mark a bead the lead may queue: Ready, and the
// branch it adopts when queued (adopt, "" for none). A bead not ready gets
// none.
func (b PlannedBead) Gate(adopt string) []string {
	if !b.Ready {
		return nil
	}
	if adopt != "" {
		return []string{beadtype.Ready, beadtype.AdoptLabel(adopt)}
	}
	return []string{beadtype.Ready}
}
