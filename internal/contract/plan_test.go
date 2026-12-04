package contract

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func bead(key string, edit ...func(*PlannedBead)) PlannedBead {
	b := PlannedBead{Key: key, Title: "Do " + key, Type: "task", Description: "why", Criteria: []string{"it works"},
		Design: "x.go. Out of scope: y.", Size: "s", Priority: 2, Ready: true}
	for _, e := range edit {
		e(&b)
	}
	return b
}

func TestPlanCheck(t *testing.T) {
	byID := map[string]Existing{
		"b-1": {ID: "b-1", Title: "Old one", Status: "open"},
		"b-2": {ID: "b-2", Title: "Busy", Status: "in_progress", Stage: "stage:implement"},
		"b-3": {ID: "b-3", Title: "Reviewing", Status: "open", Stage: "stage:review"},
		"e-1": {ID: "e-1", Title: "An epic", Status: "open", Type: "epic"},
		"d-1": {ID: "d-1", Title: "Filed here", Status: "open", DraftOf: "c1", Filed: true},
		"d-2": {ID: "d-2", Title: "Groomed here", Status: "open", DraftOf: "c1"},
		"d-3": {ID: "d-3", Title: "Filed elsewhere", Status: "open", DraftOf: "c2", Filed: true},
		"d-4": {ID: "d-4", Title: "Closed here", Status: "closed", DraftOf: "c1", Filed: true},
		"d-5": {ID: "d-5", Title: "Needed here", Status: "open", DraftOf: "c1", Filed: true},
		"d-6": {ID: "d-6", Title: "Needs d-5", Status: "open", DraftOf: "c1", Filed: true, Links: []string{"d-5"}},
		"d-7": {ID: "d-7", Title: "Done, needed d-1", Status: "closed", Links: []string{"d-1"}},
	}
	byTitle := map[string]Existing{"old one": byID["b-1"]}
	epic := func(b *PlannedBead) { b.Type, b.Size, b.Ready = "epic", "none", false }
	withdraw := func(ids ...string) Plan { return Plan{Beads: []PlannedBead{}, Withdraw: ids} }
	cases := []struct {
		name string
		conv string // the planning conversation; "" outside one
		p    Plan
		want string
	}{
		{"epic with children", "", Plan{Beads: []PlannedBead{bead("e", epic), bead("a", func(b *PlannedBead) { b.Parent = "e" }),
			bead("b", func(b *PlannedBead) { b.Parent = "e"; b.Deps = []string{"a"} })}}, ""},
		{"groom", "", Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) { b.ID = "b-1"; b.Title = "Old one" })}}, ""},
		{"existing parent and dep", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Parent = "e-1"; b.Deps = []string{"b-1"} })}}, ""},
		{"not ready may lack the bar", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Ready, b.Criteria, b.Design = false, nil, "" })}}, ""},
		{"filed twice", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Title = "old ONE" })}}, "already filed as b-1"},
		{"duplicate key", "", Plan{Beads: []PlannedBead{bead("a"), bead("a", func(b *PlannedBead) { b.Title = "Other" })}}, `"a" is used twice`},
		{"duplicate title", "", Plan{Beads: []PlannedBead{bead("a"), bead("b", func(b *PlannedBead) { b.Title = "Do a" })}}, "in the plan twice"},
		{"groom unknown", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-9" })}}, "no bead b-9"},
		{"groom busy", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-2" })}}, "nobody is working on"},
		{"groom past planning", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-3" })}}, "past planning"},
		{"ready without criteria", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Criteria = nil })}}, "needs acceptance criteria"},
		{"ready without out of scope", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Design = "x.go" })}}, "out of scope"},
		{"advanced", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) {
			b.Advanced, b.Design = true, "x.go.\n  advanced: the lock order spans packages.\nOut of scope: y."
		})}}, ""},
		{"advanced without a reason", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Advanced = true })}}, "starting 'Advanced:'"},
		{"advanced in the middle of a line", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Advanced, b.Design = true, "x.go. Advanced: hard. Out of scope: y." })}}, "starting 'Advanced:'"},
		{"advanced epic", "", Plan{Beads: []PlannedBead{bead("e", epic, func(b *PlannedBead) { b.Advanced, b.Design = true, "Advanced: hard" })}}, "an epic never runs"},
		{"bug without steps", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Type = "bug" })}}, "Steps to Reproduce"},
		{"epic sized", "", Plan{Beads: []PlannedBead{bead("e", epic, func(b *PlannedBead) { b.Size = "m" })}}, "an epic has size none"},
		{"epic ready", "", Plan{Beads: []PlannedBead{bead("e", epic, func(b *PlannedBead) { b.Ready = true })}}, "never takes a stage"},
		{"task with no size", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Size = "none" })}}, "only an epic has size none"},
		{"dangling dep", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"zz"} })}}, `"zz" is neither`},
		{"parent not an epic", "", Plan{Beads: []PlannedBead{bead("a"), bead("b", func(b *PlannedBead) { b.Parent = "a" })}}, "is not an epic"},
		{"existing parent not an epic", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) {
			b.Parent = "b-1"
			byID["b-1"] = Existing{ID: "b-1", Status: "open", Type: "task"}
		})}}, "b-1 is not an epic"},
		{"self dep", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"a"} })}}, "depend on itself"},
		{"cycle", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"b"} }), bead("b", func(b *PlannedBead) { b.Deps = []string{"a"} })}}, "a → b → a"},
		{"adopt", "", Plan{Beads: []PlannedBead{bead("a")}, Adopt: &Adopt{Branch: "x", Key: "a"}}, ""},
		{"adopt unknown key", "", Plan{Beads: []PlannedBead{bead("a")}, Adopt: &Adopt{Branch: "x", Key: "q"}}, "not a key"},
		{"withdraw a draft filed here", "c1", withdraw("d-1"), ""},
		{"withdraw outside a conversation", "", withdraw("d-1"), "only a factory plan conversation"},
		{"withdraw another conversation's draft", "c1", withdraw("d-3"), "not a draft of this conversation"},
		{"withdraw a bead that existed before", "c1", withdraw("d-2"), "existed before this conversation"},
		{"withdraw queued work", "c1", withdraw("b-1"), "not a draft of this conversation"},
		{"withdraw unknown", "c1", withdraw("b-9"), "no bead b-9"},
		{"withdraw twice", "c1", withdraw("d-1", "d-1"), "d-1 is withdrawn twice"},
		{"withdraw a closed draft", "c1", withdraw("d-4"), "d-4 is closed"},
		{"withdraw what an earlier draft depends on", "c1", withdraw("d-5"), "d-5 is a dep of d-6; withdraw or regroom it too"},
		{"withdraw it with what depends on it", "c1", withdraw("d-5", "d-6"), ""},
		{"withdraw it and regroom what depends on it", "c1", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "d-6"; b.Title = "Needs d-5" })}, Withdraw: []string{"d-5"}}, ""},
		{"withdraw and depend on it", "c1", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"d-1"} })}, Withdraw: []string{"d-1"}}, "withdrawn and used"},
		{"groom own draft", "c1", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "d-2"; b.Title = "Groomed here" })}}, ""},
		{"groom another conversation's draft", "c1", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "d-3"; b.Title = "Filed elsewhere" })}}, "draft of another planning conversation"},
		{"groom a draft by hand", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "d-2"; b.Title = "Groomed here" })}}, "draft of another planning conversation"},
		{"adopt not ready", "", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Ready = false })}, Adopt: &Adopt{Branch: "x", Key: "a"}}, "must meet the bar"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.p.Check(c.conv, byID, byTitle)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestPlanOrderAndLabels(t *testing.T) {
	p := Plan{Beads: []PlannedBead{
		bead("c", func(b *PlannedBead) { b.Deps = []string{"b"}; b.Parent = "e" }),
		bead("b", func(b *PlannedBead) { b.Parent = "e"; b.Area = "ui" }),
		bead("e", func(b *PlannedBead) { b.Type, b.Size, b.Ready = "epic", "none", false }),
	}}
	var got []string
	for _, b := range p.Order() {
		got = append(got, b.Key)
	}
	if strings.Join(got, ",") != "e,b,c" {
		t.Errorf("order %v", got)
	}
	if l := p.Beads[1].Labels(); strings.Join(l, ",") != "size:s,area:ui" {
		t.Errorf("labels %v", l)
	}
	adv := bead("a", func(b *PlannedBead) { b.Advanced = true })
	if l := adv.Labels(); strings.Join(l, ",") != "size:s,tier:advanced" {
		t.Errorf("advanced labels %v", l)
	}
	risky := bead("r", func(b *PlannedBead) { b.Risks = []string{"ci-workflows", "stored-data"} })
	if l := risky.Labels(); strings.Join(l, ",") != "size:s,allow:github,risk:stored-data" {
		t.Errorf("risk labels %v", l)
	}
	if l := p.Beads[2].Labels(); len(l) != 0 {
		t.Errorf("epic labels %v", l)
	}
	if a := p.Beads[0].Acceptance(); a != "- [ ] it works\n" {
		t.Errorf("acceptance %q", a)
	}
}

// Outside a planning conversation a ready bead takes its stage; inside one
// it is a draft with no stage, which only the lead's go queues.
func TestPlanGate(t *testing.T) {
	ready, notReady := bead("a"), bead("n", func(b *PlannedBead) { b.Ready = false })
	draft := func(stage string, filed bool) []string {
		l := []string{beadtype.Draft, beadtype.DraftOf("c1"), beadtype.DraftTo(stage)}
		if filed {
			l = append(l, beadtype.DraftFiled)
		}
		return l
	}
	for _, tt := range []struct {
		name    string
		b       PlannedBead
		adopt   string
		draftOf string
		filed   bool
		want    []string
	}{
		{"by hand", ready, "", "", true, []string{beadtype.StageImplement}},
		{"adopted by hand", ready, "x", "", true, []string{beadtype.StageCI}},
		{"filed in a conversation", ready, "", "c1", true, draft(beadtype.StageImplement, true)},
		{"groomed in a conversation", ready, "", "c1", false, draft(beadtype.StageImplement, false)},
		{"adopted in a conversation", ready, "x", "c1", true, append(draft(beadtype.StageCI, true), beadtype.DraftBranch("x"))},
		{"not ready by hand", notReady, "", "", true, nil},
		{"not ready, filed in a conversation", notReady, "", "c1", true, []string{beadtype.DraftOf("c1"), beadtype.DraftFiled}},
		{"not ready, groomed in a conversation", notReady, "", "c1", false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.b.Gate(tt.adopt, tt.draftOf, tt.filed)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Gate = %v, want %v", got, tt.want)
			}
			if tt.draftOf != "" && slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "stage:") }) {
				t.Errorf("a draft has a stage label: %v", got)
			}
		})
	}
}

// The plan's risk enum is the factory's list of risks, so every risk the
// planner may name has the lead's words.
func TestPlanRisksMatchTheList(t *testing.T) {
	f, _ := reflect.TypeOf(PlannedBead{}).FieldByName("Risks")
	var names []string
	for _, r := range beadtype.Risks {
		names = append(names, r.Name)
	}
	if got := f.Tag.Get("enum"); got != strings.Join(names, ",") {
		t.Errorf("risks enum %q, want %q", got, strings.Join(names, ","))
	}
}
