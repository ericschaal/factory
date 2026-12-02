package contract

import (
	"fmt"
	"slices"
	"strings"
)

// Plan is what the product owner files: new beads, beads groomed in place, and an
// optional branch adopted into the pipeline. The interactive product owner hands it
// to `factory beads apply`; a headless planning run returns it as its result.
// Either way it is checked whole before anything is written.
type Plan struct {
	Beads    []PlannedBead `json:"beads" desc:"The beads to file or groom, in any order."`
	Adopt    *Adopt        `json:"adopt,omitempty" desc:"Only to bring an existing branch into the pipeline."`
	Question *Question     `json:"question,omitempty" desc:"Headless only: what the lead must decide before the beads it touches can be planned."`
	Notes    string        `json:"notes" desc:"What you checked and reversible choices you made. May be empty."`
}

// PlannedBead is one bead in a plan.
type PlannedBead struct {
	Key         string   `json:"key" pattern:"^[a-z0-9][a-z0-9-]*$" desc:"A short name for this bead within the plan; deps and parent refer to it."`
	ID          string   `json:"id" desc:"An existing bead to groom instead of filing a new one; empty to file a new bead."`
	Title       string   `json:"title" min:"1" desc:"Says the change, not the area."`
	Type        string   `json:"type" enum:"task,bug,feature,chore,epic"`
	Description string   `json:"description" min:"1" desc:"What is wrong or wanted and why, in plain words. A bug has a '## Steps to Reproduce' section."`
	Criteria    []string `json:"criteria" desc:"Acceptance criteria, each checkable yes or no by reading the diff, running a command or using the product, including the test that proves the change."`
	Design      string   `json:"design" desc:"Likely files or modules, the approach if one is clearly right, and an 'Out of scope:' line."`
	Size        string   `json:"size" enum:"s,m,none" desc:"s: one focused change. m: a few files, still one PR. none: an epic."`
	Priority    int      `json:"priority" min:"0" max:"4" desc:"0 urgent to 4 someday."`
	Area        string   `json:"area" pattern:"^([a-z0-9-]+)?$" desc:"The part of the repo it touches, or empty."`
	Deps        []string `json:"deps" desc:"Beads that must merge first: keys in this plan, or ids of existing beads."`
	Parent      string   `json:"parent" desc:"Its epic: a key in this plan or an existing id; empty for none."`
	Ready       bool     `json:"ready" desc:"It meets the whole bar and goes to stage:implement (stage:ci when adopted). False files it for more planning."`
}

// Adopt brings a branch made outside the factory into the pipeline under one
// of the plan's beads.
type Adopt struct {
	Branch string `json:"branch" min:"1" desc:"The branch to adopt; its open PR is kept, or one is opened."`
	Key    string `json:"key" min:"1" desc:"The plan bead that describes the change as it should be."`
}

// Existing is what bd knows about a bead a plan refers to.
type Existing struct {
	ID, Title, Status, Stage, Type string
}

// Check holds a structurally valid plan against the beads that exist: every
// bead meets the bar it claims, references resolve, deps have no cycle, and
// nothing is filed twice. byID and byTitle (lower-cased) index the open and
// recently closed beads.
func (p Plan) Check(byID map[string]Existing, byTitle map[string]Existing) error {
	var errs []string
	add := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	keys := map[string]PlannedBead{}
	titles := map[string]bool{}
	for i, b := range p.Beads {
		at := fmt.Sprintf("/beads/%d", i)
		if _, dup := keys[b.Key]; dup {
			add("%s/key: %q is used twice", at, b.Key)
		}
		keys[b.Key] = b
		t := strings.ToLower(strings.TrimSpace(b.Title))
		if titles[t] {
			add("%s/title: %q is in the plan twice", at, b.Title)
		}
		titles[t] = true
		if b.ID == "" {
			if e, ok := byTitle[t]; ok {
				add("%s: %q is already filed as %s; groom it (set id) instead of filing it again", at, b.Title, e.ID)
			}
		} else {
			switch e, ok := byID[b.ID]; {
			case !ok:
				add("%s/id: no bead %s", at, b.ID)
			case e.Status == "in_progress" || e.Status == "closed":
				add("%s/id: %s is %s; groom only beads nobody is working on", at, b.ID, e.Status)
			case e.Stage != "" && e.Stage != "stage:implement":
				add("%s/id: %s is past planning (%s)", at, b.ID, e.Stage)
			}
		}
		if b.Type == "epic" {
			if b.Size != "none" {
				add("%s/size: an epic has size none", at)
			}
			if b.Ready {
				add("%s/ready: an epic never takes a stage; its children do", at)
			}
			if len(b.Criteria) == 0 {
				add("%s/criteria: an epic states its success criteria", at)
			}
		} else if b.Size == "none" {
			add("%s/size: only an epic has size none; split anything bigger than m under an epic", at)
		}
		if b.Ready && b.Type != "epic" {
			if len(b.Criteria) == 0 {
				add("%s/criteria: a ready bead needs acceptance criteria", at)
			}
			if !strings.Contains(strings.ToLower(b.Design), "out of scope") {
				add("%s/design: a ready bead's design names what is out of scope ('Out of scope: …')", at)
			}
		}
		if b.Type == "bug" && !strings.Contains(strings.ToLower(b.Description), "## steps to reproduce") {
			add("%s/description: a bug has a '## Steps to Reproduce' section", at)
		}
		for j, c := range b.Criteria {
			if strings.TrimSpace(c) == "" {
				add("%s/criteria/%d: empty", at, j)
			}
		}
	}
	resolve := func(at, ref string) {
		if _, ok := keys[ref]; ok {
			return
		}
		if _, ok := byID[ref]; !ok {
			add("%s: %q is neither a key in this plan nor an existing bead", at, ref)
		}
	}
	for i, b := range p.Beads {
		at := fmt.Sprintf("/beads/%d", i)
		for j, d := range b.Deps {
			if d == b.Key || d == b.ID && d != "" {
				add("%s/deps/%d: a bead cannot depend on itself", at, j)
				continue
			}
			resolve(fmt.Sprintf("%s/deps/%d", at, j), d)
		}
		if b.Parent != "" {
			resolve(at+"/parent", b.Parent)
			if pb, ok := keys[b.Parent]; ok && pb.Type != "epic" {
				add("%s/parent: %q is not an epic", at, b.Parent)
			}
			if e, ok := byID[b.Parent]; ok && e.Type != "" && e.Type != "epic" {
				add("%s/parent: %s is not an epic", at, b.Parent)
			}
		}
	}
	if c := cycle(p.Beads); c != nil {
		add("/beads: the deps form a cycle: %s", strings.Join(c, " → "))
	}
	if p.Adopt != nil {
		b, ok := keys[p.Adopt.Key]
		switch {
		case !ok:
			add("/adopt/key: %q is not a key in this plan", p.Adopt.Key)
		case b.Type == "epic":
			add("/adopt/key: adopt the change into a bead, not an epic")
		case !b.Ready:
			add("/adopt/key: the adopted bead must meet the bar (ready), so the review can check its criteria")
		}
	}
	if p.Question != nil {
		p.Question.check("/question", &errs)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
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

// Acceptance renders the criteria as the bead's checklist.
func (b PlannedBead) Acceptance() string {
	var s strings.Builder
	for _, c := range b.Criteria {
		fmt.Fprintf(&s, "- [ ] %s\n", oneLine(c))
	}
	return s.String()
}

// Labels are the labels the bead carries: size, area, and the stage when it
// is ready (stage:ci when it is adopted).
func (b PlannedBead) Labels(adopted bool) []string {
	var out []string
	if b.Size == "s" || b.Size == "m" {
		out = append(out, "size:"+b.Size)
	}
	if b.Area != "" {
		out = append(out, "area:"+b.Area)
	}
	switch {
	case adopted:
		out = append(out, "stage:ci")
	case b.Ready:
		out = append(out, "stage:implement")
	}
	return out
}
