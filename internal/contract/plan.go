package contract

import (
	"fmt"
	"slices"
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

// Check holds a structurally valid plan against the beads that exist: every
// bead meets the bar it claims, references resolve, deps have no cycle,
// nothing is filed twice, and only Backlog beads nobody works on are
// changed. byID and byTitle (lower-cased) index the open and recently closed
// beads.
func (p Plan) Check(byID map[string]Existing, byTitle map[string]Existing) error {
	var errs []string
	keys := map[string]PlannedBead{}
	titles := map[string]bool{}
	for i, b := range p.Beads {
		at := fmt.Sprintf("/beads/%d", i)
		if _, dup := keys[b.Key]; dup {
			addf(&errs, "%s/key: %q is used twice", at, b.Key)
		}
		keys[b.Key] = b
		t := strings.ToLower(strings.TrimSpace(b.Title))
		if titles[t] {
			addf(&errs, "%s/title: %q is in the plan twice", at, b.Title)
		}
		titles[t] = true
		b.checkExisting(at, t, byID, byTitle, &errs)
		b.checkShape(at, &errs)
		b.checkBar(at, &errs)
		b.checkQuestions(at, &errs)
		b.checkText(at, &errs)
	}
	refs := planRefs{keys: keys, byID: byID}
	for i, b := range p.Beads {
		refs.check(fmt.Sprintf("/beads/%d", i), b, &errs)
	}
	if c := cycle(p.Beads); c != nil {
		addf(&errs, "/beads: the deps form a cycle: %s", strings.Join(c, " → "))
	}
	if p.Adopt != nil {
		p.Adopt.check(keys, &errs)
	}
	return joinErrs(errs)
}

// checkExisting holds b against the bead it changes, or, when it files a new
// one, against the beads with its title (t, lower-cased).
func (b PlannedBead) checkExisting(at, t string, byID, byTitle map[string]Existing, errs *[]string) {
	if b.ID == "" {
		if e, ok := byTitle[t]; ok {
			addf(errs, "%s: %q is already filed as %s; change it (set id) instead of filing it again", at, b.Title, e.ID)
		}
		return
	}
	switch e, ok := byID[b.ID]; {
	case !ok:
		addf(errs, "%s/id: no bead %s", at, b.ID)
	case e.Status == beadtype.StatusInProgress || e.Status == beadtype.StatusClosed:
		addf(errs, "%s/id: %s is %s; change only beads nobody is working on", at, b.ID, e.Status)
	case e.Stage != "":
		addf(errs, "%s/id: %s was queued (%s); only the lead can drop it now", at, b.ID, e.Stage)
	case e.Replanning:
		addf(errs, "%s/id: %s is being replanned with the lead's answers; leave it until that ends", at, b.ID)
	}
}

// checkShape holds an epic to what an epic is, and anything else to not
// being one.
func (b PlannedBead) checkShape(at string, errs *[]string) {
	if b.Type != "epic" {
		if b.Size == "none" {
			addf(errs, "%s/size: only an epic has size none; split anything bigger than m under an epic", at)
		}
		return
	}
	if b.Size != "none" {
		addf(errs, "%s/size: an epic has size none", at)
	}
	if b.Ready {
		addf(errs, "%s/ready: an epic never takes a stage; its children do", at)
	}
	if len(b.Criteria) == 0 {
		addf(errs, "%s/criteria: an epic states its success criteria", at)
	}
	if b.Advanced {
		addf(errs, "%s/advanced: an epic never runs; mark its children", at)
	}
}

// checkBar holds a ready bead to the bar it claims.
func (b PlannedBead) checkBar(at string, errs *[]string) {
	if !b.Ready || b.Type == "epic" {
		return
	}
	if len(b.Criteria) == 0 {
		addf(errs, "%s/criteria: a ready bead needs acceptance criteria", at)
	}
	if !strings.Contains(strings.ToLower(b.Design), "out of scope") {
		addf(errs, "%s/design: a ready bead's design names what is out of scope ('Out of scope: …')", at)
	}
}

func (b PlannedBead) checkQuestions(at string, errs *[]string) {
	switch {
	case b.Ready && len(b.Questions) > 0:
		addf(errs, "%s/questions: a ready bead asks nothing; drop the questions or set ready false", at)
	case !b.Ready && b.Type != "epic" && len(b.Questions) == 0:
		addf(errs, "%s/questions: a bead that is not ready asks the lead what would make it ready", at)
	case len(b.Questions) > MaxQuestions:
		addf(errs, "%s/questions: at most %d at a time; ask the ones that decide the most", at, MaxQuestions)
	}
	for j, q := range b.Questions {
		q.check(fmt.Sprintf("%s/questions/%d", at, j), []string{ThenPark, ThenClose}, errs)
	}
}

// checkText holds the description, design and criteria to what the bead's
// type and tier need in them.
func (b PlannedBead) checkText(at string, errs *[]string) {
	if b.Type == "bug" && !strings.Contains(strings.ToLower(b.Description), "## steps to reproduce") {
		addf(errs, "%s/description: a bug has a '## Steps to Reproduce' section", at)
	}
	if b.Advanced && !HasAdvancedReason(b.Design) {
		addf(errs, "%s/design: an advanced bead's design says why, on a line starting 'Advanced:'", at)
	}
	for j, c := range b.Criteria {
		if strings.TrimSpace(c) == "" {
			addf(errs, "%s/criteria/%d: empty", at, j)
		}
	}
}

// planRefs resolves a plan's references: keys are the plan's beads by key,
// byID the existing beads.
type planRefs struct {
	keys map[string]PlannedBead
	byID map[string]Existing
}

// check holds b's deps and parent to beads that exist and fit.
func (r planRefs) check(at string, b PlannedBead, errs *[]string) {
	existingParent := ""
	if b.ID != "" {
		existingParent = r.byID[b.ID].Parent
	}
	for j, d := range b.Deps {
		dat := fmt.Sprintf("%s/deps/%d", at, j)
		switch {
		case d == b.Key || d == b.ID && d != "":
			addf(errs, "%s: a bead cannot depend on itself", dat)
		case d != "" && (b.Parent != "" && r.beadID(d) == r.beadID(b.Parent) || existingParent != "" && r.beadID(d) == existingParent):
			addf(errs, "%s: %q is the bead's parent epic, not a dep", dat, d)
		default:
			r.resolve(dat, d, errs)
		}
	}
	if b.Parent == "" {
		return
	}
	r.resolve(at+"/parent", b.Parent, errs)
	if pb, ok := r.keys[b.Parent]; ok && pb.Type != "epic" {
		addf(errs, "%s/parent: %q is not an epic", at, b.Parent)
	}
	if e, ok := r.byID[b.Parent]; ok && e.Type != "" && e.Type != "epic" {
		addf(errs, "%s/parent: %s is not an epic", at, b.Parent)
	}
}

func (r planRefs) resolve(at, ref string, errs *[]string) {
	if _, ok := r.keys[ref]; ok {
		return
	}
	if _, ok := r.byID[ref]; !ok {
		addf(errs, "%s: %q is neither a key in this plan nor an existing bead", at, ref)
	}
}

// beadID is the existing bead ref names: the id a plan key changes, or ref.
func (r planRefs) beadID(ref string) string {
	if pb, ok := r.keys[ref]; ok && pb.ID != "" {
		return pb.ID
	}
	return ref
}

// check holds a to a ready, non-epic bead of the plan (keys).
func (a Adopt) check(keys map[string]PlannedBead, errs *[]string) {
	b, ok := keys[a.Key]
	switch {
	case !ok:
		addf(errs, "/adopt/key: %q is not a key in this plan", a.Key)
	case b.Type == "epic":
		addf(errs, "/adopt/key: adopt the change into a bead, not an epic")
	case !b.Ready:
		addf(errs, "/adopt/key: the adopted bead must meet the bar (ready), so the review can check its criteria")
	}
}

// Lint returns warnings for beads in the plan that meet Check's bar but miss
// a convention, such as opening their description with "You get:".
func (p Plan) Lint() []string {
	var out []string
	for i, b := range p.Beads {
		if !strings.HasPrefix(strings.TrimSpace(b.Description), "You get:") {
			ref := b.ID
			if ref == "" {
				ref = b.Key
			}
			if ref == "" {
				ref = fmt.Sprintf("/beads/%d", i)
			}
			out = append(out, fmt.Sprintf(`%s: description does not start with "You get:"`, ref))
		}
	}
	return out
}

// cycle returns a dependency cycle among the plan's own beads, nil if none.
func cycle(bs []PlannedBead) []string {
	deps := map[string][]string{}
	for _, b := range bs {
		deps[b.Key] = b.Deps
	}
	state := map[string]int{} // 1 visiting, 2 done
	var path []string
	var visit func(k string) []string
	visit = func(k string) []string {
		switch state[k] {
		case 1:
			i := slices.Index(path, k)
			return append(append([]string{}, path[i:]...), k)
		case 2:
			return nil
		}
		state[k] = 1
		path = append(path, k)
		for _, d := range deps[k] {
			if _, ours := deps[d]; ours {
				if c := visit(d); c != nil {
					return c
				}
			}
		}
		path = path[:len(path)-1]
		state[k] = 2
		return nil
	}
	for _, b := range bs {
		if c := visit(b.Key); c != nil {
			return c
		}
	}
	return nil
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

// HasAdvancedReason reports whether design has a line starting
// "Advanced:", which says why a bead runs on the advanced models.
func HasAdvancedReason(design string) bool {
	for l := range strings.Lines(design) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "advanced:") {
			return true
		}
	}
	return false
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

// CheckCovered holds every bead's covered risks to the product brief: the
// bead names one of its goals, and that goal says the words quoted.
func (p Plan) CheckCovered(brief Brief) error {
	var errs []string
	for i, b := range p.Beads {
		at := fmt.Sprintf("/beads/%d", i)
		g := brief.Goal(b.Goal)
		if b.Goal != "" && g == nil {
			addf(&errs, "%s/goal: %q is not a goal of the product brief (%s); leave it empty for none", at, b.Goal, strings.Join(brief.GoalIDs(), ", "))
		}
		for _, e := range CheckCovered(g, b.Risks, b.Covered) {
			errs = append(errs, at+e)
		}
	}
	return joinErrs(errs)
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

// ReplanScope holds a replan of bead id to that bead and the beads it splits
// into: the plan changes id once, and files nothing but beads under it, which
// it then must make an epic. It adopts nothing.
func (p Plan) ReplanScope(id string) error {
	var errs []string
	key := ""
	for _, b := range p.Beads {
		if b.ID == id {
			if key != "" {
				errs = append(errs, fmt.Sprintf("%s is in the plan twice", id))
			}
			key = b.Key
		}
	}
	if key == "" {
		return fmt.Errorf("the plan does not change %s; set its id on the bead in the plan", id)
	}
	for i, b := range p.Beads {
		switch {
		case b.Key == key:
		case b.ID != "":
			errs = append(errs, fmt.Sprintf("/beads/%d/id: change only %s; leave %s for the lead", i, id, b.ID))
		case b.Parent != key:
			errs = append(errs, fmt.Sprintf("/beads/%d/parent: a new bead goes under %s (key %q), split from it", i, id, key))
		}
	}
	if p.Adopt != nil {
		errs = append(errs, "/adopt: a replan adopts no branch")
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}
