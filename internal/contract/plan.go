package contract

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Plan is what the product owner files: new beads, beads groomed in place, and an
// optional branch adopted into the pipeline. The interactive product owner hands it
// to `factory beads apply`; a headless planning run returns it as its result.
// Either way it is checked whole before anything is written.
type Plan struct {
	Beads    []PlannedBead `json:"beads" desc:"The beads to file or groom, in any order."`
	Adopt    *Adopt        `json:"adopt,omitempty" desc:"Only to bring an existing branch into the pipeline."`
	Withdraw []string      `json:"withdraw,omitempty" desc:"With the lead only: ids of drafts this conversation filed that the lead rejected; they are deleted."`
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
	Advanced    bool     `json:"advanced" desc:"True only for a bead a default model would likely get wrong (subtle concurrency, a data migration, security, an area that broke before); it runs on the advanced models. Say why in the design, on a line starting 'Advanced:'."`
	Priority    int      `json:"priority" min:"0" max:"4" desc:"0 urgent to 4 someday."`
	Risks       []string `json:"risks,omitempty" enum:"ci-workflows,stored-data,dependency,security,deletes-data" desc:"What the change needs the lead to allow: ci-workflows (edits .github/), stored-data (changes or migrates stored data or a stored format), dependency (adds one), security, deletes-data. Queueing the bead allows exactly these; empty for none."`
	Area        string   `json:"area" pattern:"^([a-z0-9-]+)?$" desc:"The part of the repo it touches, or empty."`
	Deps        []string `json:"deps" desc:"Beads that must merge first: keys in this plan, or ids of existing beads."`
	Parent      string   `json:"parent" desc:"Its epic: a key in this plan or an existing id; empty for none."`
	Ready       bool     `json:"ready" desc:"It meets the whole bar and goes to stage:implement (stage:ci when adopted), with the lead as a draft until the lead says go. False files it for more planning."`
}

// Adopt brings a branch made outside the factory into the pipeline under one
// of the plan's beads.
type Adopt struct {
	Branch string `json:"branch" min:"1" desc:"The branch to adopt; its open PR is kept, or one is opened."`
	Key    string `json:"key" min:"1" desc:"The plan bead that describes the change as it should be."`
}

// Existing is what bd knows about a bead a plan refers to.
type Existing struct {
	ID, Title, Status, Stage, Type, Assignee string
	// DraftOf is the planning conversation whose draft it is, "" if none.
	DraftOf string
	// Filed: that conversation filed it, rather than groomed a bead that
	// existed before.
	Filed bool
	// Links are the beads it depends on or sits under.
	Links []string
}

// Check holds a structurally valid plan against the beads that exist: every
// bead meets the bar it claims, references resolve, deps have no cycle,
// nothing is filed twice, and only the conversation's own drafts are
// groomed or withdrawn. conversation is the planning conversation applying
// it, "" outside one. byID and byTitle (lower-cased) index the open and
// recently closed beads.
func (p Plan) Check(conversation string, byID map[string]Existing, byTitle map[string]Existing) error {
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
			case e.DraftOf != "" && e.DraftOf != conversation:
				add("%s/id: %s is a draft of another planning conversation; it waits for the lead's answer there", at, b.ID)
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
			if b.Advanced {
				add("%s/advanced: an epic never runs; mark its children", at)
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
		if b.Advanced && !HasAdvancedReason(b.Design) {
			add("%s/design: an advanced bead's design says why, on a line starting 'Advanced:'", at)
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
	used := map[string]bool{}
	groomed := map[string]bool{} // their links are the plan's from now on
	for _, b := range p.Beads {
		groomed[b.ID] = true
		for _, ref := range append([]string{b.ID, b.Parent}, b.Deps...) {
			used[ref] = true
		}
	}
	// linkedBy names, for each bead, an open bead the plan leaves alone that
	// depends on it or sits under it: withdrawing it would drop that link.
	leaving := map[string]bool{}
	for _, id := range p.Withdraw {
		leaving[id] = true
	}
	linkedBy := map[string]string{}
	for _, e := range byID {
		if e.Status == "closed" || leaving[e.ID] || groomed[e.ID] {
			continue
		}
		for _, l := range e.Links {
			if cur, ok := linkedBy[l]; !ok || e.ID < cur {
				linkedBy[l] = e.ID
			}
		}
	}
	withdrawn := map[string]bool{}
	for i, id := range p.Withdraw {
		at := fmt.Sprintf("/withdraw/%d", i)
		e, ok := byID[id]
		switch {
		case conversation == "":
			add("%s: only a factory plan conversation withdraws its drafts", at)
		case withdrawn[id]:
			add("%s: %s is withdrawn twice", at, id)
		case !ok:
			add("%s: no bead %s", at, id)
		case e.Status == "closed":
			add("%s: %s is closed; withdraw deletes only open drafts", at, id)
		case e.DraftOf != conversation:
			add("%s: %s is not a draft of this conversation", at, id)
		case !e.Filed:
			add("%s: %s existed before this conversation; withdraw deletes only beads it filed (groom it with ready false instead)", at, id)
		case e.Assignee != "":
			add("%s: %s is held by %s", at, id, e.Assignee)
		case used[id]:
			add("%s: %s is withdrawn and used in this plan", at, id)
		case linkedBy[id] != "":
			add("%s: %s is a dep of %s; withdraw or regroom it too", at, id, linkedBy[id])
		}
		withdrawn[id] = true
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
	return out
}

// Gate are the labels that take a ready bead into the pipeline: its stage
// (stage:ci when it adopts branch adopt, "" for none). In a planning
// conversation (draftOf) they are the draft labels instead, which hold it,
// and the branch, until the lead's go adopts the branch and gives it that
// stage; filed says the conversation created the bead. A bead that is not
// ready gets none, except that one the conversation filed stays marked as
// filed there, so the lead's answer can still delete it.
func (b PlannedBead) Gate(adopt, draftOf string, filed bool) []string {
	stage := beadtype.StageImplement
	switch {
	case adopt != "":
		stage = beadtype.StageCI
	case !b.Ready && draftOf != "" && filed:
		return []string{beadtype.DraftOf(draftOf), beadtype.DraftFiled}
	case !b.Ready:
		return nil
	}
	if draftOf == "" {
		return []string{stage}
	}
	out := []string{beadtype.Draft, beadtype.DraftOf(draftOf), beadtype.DraftTo(stage)}
	if filed {
		out = append(out, beadtype.DraftFiled)
	}
	if adopt != "" {
		out = append(out, beadtype.DraftBranch(adopt))
	}
	return out
}
