package contract

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Backlog refinement is the product owner's second job, next to planning: it
// triages the backlog, closes stale follow-ups, makes the next item ready,
// and adds ideas within the repo's product brief. The dispatcher hands it only the
// beads it may touch, checks the result here, and applies each move with a
// guard, skipping any bead that changed since the brief.

// MaxIdeas is how many new ideas one round may file.
const MaxIdeas = 2

// RefineInput is what a refinement round reads.
type RefineInput struct {
	Product Brief         `json:"product"` // the repo's product brief: how to rate beads, what ideas may be about
	Backlog []BacklogBead `json:"backlog"` // the beads this round may touch
	// InFlight are the beads queued or being built, shown so a backlog bead
	// repeating one can be closed; no move may name them.
	InFlight []InFlightBead `json:"in_flight"`
	// Ready is how many beads this round may make ready: the queue's room
	// (one bead that could start per run slot, less those queued or shaped).
	Ready int `json:"ready"`
	// Plan is how many beads this round may send to the planner: one while
	// other work is going, every slot when nothing is, less the earlier
	// rounds' sends the planner or the lead still has.
	Plan int `json:"plan"`
	// Titles are every other bead's title, closed ones too, lower-cased.
	Titles []string `json:"titles"`
	// Limit is the round's time limit; 0 for none.
	Limit time.Duration `json:"limit,omitempty"`
}

// BacklogBead is a bead nobody is working on and nothing has queued: open
// without a stage, or deferred.
type BacklogBead struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Type        string   `json:"type"`
	Status      string   `json:"status"`
	Priority    int      `json:"priority"`
	Labels      []string `json:"labels,omitempty"`
	Description string   `json:"description,omitempty"`
	Design      string   `json:"design,omitempty"`
	Criteria    string   `json:"criteria,omitempty"`
	// Own: the factory filed it, as a follow-up or an earlier round's idea.
	Own bool `json:"own"`
	// Closable: an own bead with nothing depending on it. Anything else is
	// only ever suggested for closing.
	Closable bool `json:"closable"`
	// Hash is the bead's content when the brief was written.
	Hash string `json:"-"`
}

// InFlightBead is a bead queued or being built, as refinement sees it.
type InFlightBead struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Severity string `json:"severity,omitempty"`
	Goal     string `json:"goal,omitempty"`
}

// Refine is a refinement round's result.
type Refine struct {
	Moves []Move `json:"moves" desc:"What to do with backlog beads, at most one move per bead."`
	Ideas []Idea `json:"ideas" desc:"New ideas within the product brief, filed deferred. At most 2, and none when there is no brief."`
	Notes string `json:"notes" desc:"For the lead: what you checked, and beads you suggest closing that are not closable. May be empty."`
	Problem
}

// Move is one change to a backlog bead.
type Move struct {
	ID     string  `json:"id" min:"1" desc:"A bead in the brief's backlog."`
	Action string  `json:"action" enum:"ready,update,rate,plan,defer,close" desc:"ready: spec it fully and queue it; it joins the queue by itself, or waits for the lead's yes when it names a risk. update: rewrite its spec, rating or risks, leave it waiting. rate: change only its rating; the one move allowed on a queued or in-flight bead, for when the product brief's goals changed. plan: send it to the planner, who asks the lead what only they can say; for a bead worth doing next whose goal or scope is unclear. defer: set it aside. close: only a closable bead."`
	Reason string  `json:"reason" min:"1" desc:"Why, in one line the lead reads in the report."`
	Spec   *Respec `json:"spec,omitempty" desc:"The bead as it should be: required for ready and update, absent otherwise."`
	Rating *Rating `json:"rating,omitempty" desc:"The bead's new rating: required for rate, absent otherwise."`
}

// Respec is a bead's planning fields, as refinement rewrites them.
type Respec struct {
	Title       string   `json:"title" min:"1" desc:"Says the change, not the area."`
	Description string   `json:"description" min:"1" desc:"Opens with 'You get: …' and 'Watch out: …' lines for a developer who knows the project but not its internals, then a blank line and the detail. A bug keeps its '## Steps to Reproduce' section."`
	Criteria    []string `json:"criteria" desc:"Acceptance criteria, each checkable yes or no, including the test that proves the change."`
	Design      string   `json:"design" desc:"Likely files, the approach if clear, and an 'Out of scope:' line."`
	Size        string   `json:"size" enum:"s,m" desc:"s: one focused change, in one or two files. m: a few files, still one PR. Size the change as it is; narrow the spec to make it s, never the label."`
	Advanced    bool     `json:"advanced" desc:"True only for a bead a default model would likely get wrong (subtle concurrency, a data migration, security, an area that broke before); it runs on the advanced models. Say why in the design, on a line starting 'Advanced:'."`
	Rating
	Risks []string `json:"risks" enum:"factory-rules,ci-workflows,stored-data,dependency,security,deletes-data,design" desc:"What the change needs the lead to allow: factory-rules (changes what the agents read and follow: skills, AGENTS.md, CLAUDE.md, .claude/, .factory/, or the code that runs them), ci-workflows (edits .github/), stored-data (changes or migrates stored data or a stored format), dependency (adds or upgrades one), security (auth, secrets, permissions), deletes-data (removes something that cannot come back), design (restructures code, or drifts from the goal). Selecting the bead allows exactly these; empty for none."`
}

// Idea is a new bead refinement files, deferred, within the product brief.
type Idea struct {
	Title       string `json:"title" min:"1" desc:"Says the change, not the area."`
	Type        string `json:"type" enum:"task,chore"`
	Description string `json:"description" min:"1" desc:"Opens with 'You get: …' and 'Watch out: …' lines for a developer who knows the project but not its internals, then a blank line and the detail, citing the goal it serves by its id, or the part of the purpose."`
	Rating
}

// Rating is what code computes a bead's priority from: how bad the problem
// is, and the product brief's goal it serves (pipeline.Level).
type Rating struct {
	Severity string `json:"severity" enum:"broken,blocker,workaround,none" desc:"How bad the problem is now. broken: main or the factory does not work. blocker: it blocks work people rely on now, with no way around it. workaround: it costs something now, with a way around it. none: nothing is broken; it is an improvement. Code computes the priority from this and the goal."`
	Goal     string `json:"goal" desc:"The id of the product brief's goal this serves, or empty for none. Ask: can the goal be done without this? If not, it serves the goal; work that is only nice to have beside the goal does not."`
}

// Check holds a structurally valid result against its input.
func (r Refine) Check(in RefineInput) error {
	c := newRefineCheck(in)
	seen := map[string]bool{}
	for i, m := range r.Moves {
		at := fmt.Sprintf("/moves/%d", i)
		b, ok := c.backlog[m.ID]
		if !ok && (m.Action != "rate" || !c.inFlight[m.ID]) {
			addf(&c.errs, "%s/id: %s is not in the backlog you were given; leave it alone", at, m.ID)
			continue
		}
		if seen[m.ID] {
			addf(&c.errs, "%s/id: %s has more than one move", at, m.ID)
		}
		seen[m.ID] = true
		c.checkFields(at, m)
		c.checkAction(at, m, b)
		if m.Spec != nil {
			c.checkSpec(at, *m.Spec, b)
		}
	}
	c.checkIdeas(r.Ideas)
	return joinErrs(c.errs)
}

// refineCheck is a refinement result's check in progress: the input, indexed,
// the moves counted so far, and the errors.
type refineCheck struct {
	in          RefineInput
	backlog     map[string]BacklogBead
	titles      map[string]bool
	inFlight    map[string]bool
	goals       []string
	ready, plan int
	errs        []string
}

func newRefineCheck(in RefineInput) *refineCheck {
	c := &refineCheck{
		in:       in,
		backlog:  map[string]BacklogBead{},
		titles:   map[string]bool{},
		inFlight: map[string]bool{},
		goals:    in.Product.GoalIDs(),
	}
	for _, b := range in.Backlog {
		c.backlog[b.ID] = b
	}
	for _, t := range in.Titles {
		c.titles[t] = true
	}
	for _, b := range in.InFlight {
		c.inFlight[b.ID] = true
	}
	return c
}

func (c *refineCheck) checkGoal(at, goal string) {
	if goal != "" && !slices.Contains(c.goals, goal) {
		addf(&c.errs, "%s/goal: %q is not a goal of the product brief (%s); leave it empty for none", at, goal, strings.Join(c.goals, ", "))
	}
}

// checkFields holds the move's spec and rating to its action.
func (c *refineCheck) checkFields(at string, m Move) {
	needsSpec := m.Action == "ready" || m.Action == "update"
	if needsSpec != (m.Spec != nil) {
		addf(&c.errs, "%s/spec: give a spec with ready and update, and only then", at)
	}
	if (m.Action == "rate") != (m.Rating != nil) {
		addf(&c.errs, "%s/rating: give a rating with rate, and only then", at)
	}
	if m.Spec != nil {
		c.checkGoal(at+"/spec", m.Spec.Goal)
	}
	if m.Rating != nil {
		c.checkGoal(at+"/rating", m.Rating.Goal)
	}
	if m.Spec != nil && m.Spec.Advanced && !HasAdvancedReason(m.Spec.Design) {
		addf(&c.errs, "%s/spec/design: an advanced bead's design says why, on a line starting 'Advanced:'", at)
	}
}

// checkAction holds the move to what its action allows on b.
func (c *refineCheck) checkAction(at string, m Move, b BacklogBead) {
	switch m.Action {
	case "ready":
		c.ready++
		if c.ready == c.in.Ready+1 {
			addf(&c.errs, "%s: this round may make at most %d bead(s) ready", at, c.in.Ready)
		}
		if m.Spec != nil {
			c.checkReady(at, *m.Spec)
		}
	case "plan":
		c.plan++
		if c.plan == c.in.Plan+1 {
			addf(&c.errs, "%s: this round may send at most %d bead(s) to the planner", at, c.in.Plan)
		}
	case "defer":
		if b.Status == beadtype.StatusDeferred {
			addf(&c.errs, "%s: %s is already deferred", at, m.ID)
		}
	case "close":
		if !b.Closable {
			addf(&c.errs, "%s: %s is not closable (not a follow-up or idea, or other beads depend on it); suggest it in the notes instead", at, m.ID)
		}
	}
}

// checkReady holds the spec of a bead made ready to the bar.
func (c *refineCheck) checkReady(at string, s Respec) {
	if len(s.Criteria) == 0 {
		addf(&c.errs, "%s/spec/criteria: a ready bead needs acceptance criteria", at)
	}
	if !strings.Contains(strings.ToLower(s.Design), "out of scope") {
		addf(&c.errs, "%s/spec/design: a ready bead's design names what is out of scope ('Out of scope: …')", at)
	}
}

// checkSpec holds the spec rewriting b to b's type and the other beads.
func (c *refineCheck) checkSpec(at string, s Respec, b BacklogBead) {
	for j, cr := range s.Criteria {
		if strings.TrimSpace(cr) == "" {
			addf(&c.errs, "%s/spec/criteria/%d: empty", at, j)
		}
	}
	if b.Type == "bug" && !strings.Contains(strings.ToLower(s.Description), "## steps to reproduce") {
		addf(&c.errs, "%s/spec/description: a bug keeps its '## Steps to Reproduce' section", at)
	}
	t := strings.ToLower(strings.TrimSpace(s.Title))
	if t != strings.ToLower(strings.TrimSpace(b.Title)) && c.titles[t] {
		addf(&c.errs, "%s/spec/title: another bead is already called %q", at, s.Title)
	}
}

func (c *refineCheck) checkIdeas(ideas []Idea) {
	if len(ideas) > 0 && c.in.Product.Empty() {
		addf(&c.errs, "/ideas: there is no product brief to keep ideas in bounds, so file none")
	}
	if len(ideas) > MaxIdeas {
		addf(&c.errs, "/ideas: at most %d ideas per round", MaxIdeas)
	}
	for i, idea := range ideas {
		t := strings.ToLower(strings.TrimSpace(idea.Title))
		if c.titles[t] {
			addf(&c.errs, "/ideas/%d/title: a bead called %q already exists (closed ones count: the lead may have dropped it)", i, idea.Title)
		}
		c.checkGoal(fmt.Sprintf("/ideas/%d", i), idea.Goal)
		c.titles[t] = true
	}
}

// Acceptance renders the criteria as the bead's checklist.
func (s Respec) Acceptance() string {
	return PlannedBead{Criteria: s.Criteria}.Acceptance()
}

// RiskLabels are the bead labels for the risks s names.
func (s Respec) RiskLabels() []string {
	var out []string
	for _, r := range s.Risks {
		if l := beadtype.RiskLabel(r); !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// Brief renders the input as the refinement run reads it.
func (in RefineInput) Brief() string {
	var b strings.Builder
	b.WriteString("# Backlog refinement brief\n\n")
	switch in.Ready {
	case 0:
		b.WriteString("The queue is full: make none ready this round.\n\n")
	case 1:
		b.WriteString("The queue has room for one: you may make one bead ready this round.\n\n")
	default:
		fmt.Fprintf(&b, "The queue has room for %d: you may make up to %d beads ready this round.\n\n", in.Ready, in.Ready)
	}
	switch in.Plan {
	case 0:
		b.WriteString("The planner or the lead still has the beads you sent the planner: send none this round.\n\n")
	case 1:
		b.WriteString("You may send one bead to the planner this round.\n\n")
	default:
		fmt.Fprintf(&b, "You may send up to %d beads to the planner this round.\n\n", in.Plan)
	}
	if l := limitLine(in.Limit, "A round that reaches it is stopped, and none of its moves are applied."); l != "" {
		b.WriteString(l + "\n")
	}
	fmt.Fprintf(&b, "## Product brief\n\n%s\n## Backlog (%d beads you may touch)\n", in.Product.Render(), len(in.Backlog))
	for _, x := range in.Backlog {
		closable := ""
		switch {
		case x.Closable:
			closable = ", the factory's, closable"
		case x.Own:
			closable = ", the factory's"
		}
		fmt.Fprintf(&b, "\n### %s — %s\n\n%s, P%d, %s%s", x.ID, x.Title, x.Type, x.Priority, x.Status, closable)
		if len(x.Labels) > 0 {
			fmt.Fprintf(&b, ", labels: %s", strings.Join(x.Labels, " "))
		}
		b.WriteString("\n")
		for _, part := range [][2]string{{"Description", x.Description}, {"Design", x.Design}, {"Criteria", x.Criteria}} {
			if t := strings.TrimSpace(part[1]); t != "" {
				fmt.Fprintf(&b, "\n%s:\n%s\n", part[0], t)
			}
		}
	}
	if len(in.InFlight) > 0 {
		fmt.Fprintf(&b, "\n## Queued or being built (%d beads you may only rate)\n\n", len(in.InFlight))
		for _, x := range in.InFlight {
			rating := "not rated"
			if x.Severity != "" {
				rating = "severity " + x.Severity + ", goal " + cmp.Or(x.Goal, "none")
			}
			fmt.Fprintf(&b, "- %s — %s (%s)\n", x.ID, x.Title, rating)
		}
	}
	return b.String()
}
