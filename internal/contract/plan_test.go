package contract

import (
	"strings"
	"testing"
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
	}
	byTitle := map[string]Existing{"old one": byID["b-1"]}
	epic := func(b *PlannedBead) { b.Type, b.Size, b.Ready = "epic", "none", false }
	cases := []struct {
		name string
		p    Plan
		want string
	}{
		{"epic with children", Plan{Beads: []PlannedBead{bead("e", epic), bead("a", func(b *PlannedBead) { b.Parent = "e" }),
			bead("b", func(b *PlannedBead) { b.Parent = "e"; b.Deps = []string{"a"} })}}, ""},
		{"groom", Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) { b.ID = "b-1"; b.Title = "Old one" })}}, ""},
		{"existing parent and dep", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Parent = "e-1"; b.Deps = []string{"b-1"} })}}, ""},
		{"not ready may lack the bar", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Ready, b.Criteria, b.Design = false, nil, "" })}}, ""},
		{"filed twice", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Title = "old ONE" })}}, "already filed as b-1"},
		{"duplicate key", Plan{Beads: []PlannedBead{bead("a"), bead("a", func(b *PlannedBead) { b.Title = "Other" })}}, `"a" is used twice`},
		{"duplicate title", Plan{Beads: []PlannedBead{bead("a"), bead("b", func(b *PlannedBead) { b.Title = "Do a" })}}, "in the plan twice"},
		{"groom unknown", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-9" })}}, "no bead b-9"},
		{"groom busy", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-2" })}}, "nobody is working on"},
		{"groom past planning", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-3" })}}, "past planning"},
		{"ready without criteria", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Criteria = nil })}}, "needs acceptance criteria"},
		{"ready without out of scope", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Design = "x.go" })}}, "out of scope"},
		{"bug without steps", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Type = "bug" })}}, "Steps to Reproduce"},
		{"epic sized", Plan{Beads: []PlannedBead{bead("e", epic, func(b *PlannedBead) { b.Size = "m" })}}, "an epic has size none"},
		{"epic ready", Plan{Beads: []PlannedBead{bead("e", epic, func(b *PlannedBead) { b.Ready = true })}}, "never takes a stage"},
		{"task with no size", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Size = "none" })}}, "only an epic has size none"},
		{"dangling dep", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"zz"} })}}, `"zz" is neither`},
		{"parent not an epic", Plan{Beads: []PlannedBead{bead("a"), bead("b", func(b *PlannedBead) { b.Parent = "a" })}}, "is not an epic"},
		{"existing parent not an epic", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) {
			b.Parent = "b-1"
			byID["b-1"] = Existing{ID: "b-1", Status: "open", Type: "task"}
		})}}, "b-1 is not an epic"},
		{"self dep", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"a"} })}}, "depend on itself"},
		{"cycle", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"b"} }), bead("b", func(b *PlannedBead) { b.Deps = []string{"a"} })}}, "a → b → a"},
		{"adopt", Plan{Beads: []PlannedBead{bead("a")}, Adopt: &Adopt{Branch: "x", Key: "a"}}, ""},
		{"adopt unknown key", Plan{Beads: []PlannedBead{bead("a")}, Adopt: &Adopt{Branch: "x", Key: "q"}}, "not a key"},
		{"adopt not ready", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Ready = false })}, Adopt: &Adopt{Branch: "x", Key: "a"}}, "must meet the bar"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.p.Check(byID, byTitle)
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
	if l := p.Beads[1].Labels(false); strings.Join(l, ",") != "size:s,area:ui,stage:implement" {
		t.Errorf("labels %v", l)
	}
	if l := p.Beads[1].Labels(true); l[len(l)-1] != "stage:ci" {
		t.Errorf("adopted labels %v", l)
	}
	if l := p.Beads[2].Labels(false); len(l) != 0 {
		t.Errorf("epic labels %v", l)
	}
	if a := p.Beads[0].Acceptance(); a != "- [ ] it works\n" {
		t.Errorf("acceptance %q", a)
	}
}
