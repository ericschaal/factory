package contract

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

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
