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
		"b-4": {ID: "b-4", Title: "Selected", Status: "open", Stage: "stage:implement"},
		"e-1": {ID: "e-1", Title: "An epic", Status: "open", Type: "epic"},
		"b-5": {ID: "b-5", Title: "Replanning", Status: "open", Replanning: true},
		"b-6": {ID: "b-6", Title: "Child bead", Status: "open", Type: "task", Parent: "e-1"},
	}
	byTitle := map[string]Existing{"old one": byID["b-1"]}
	epic := func(b *PlannedBead) { b.Type, b.Size, b.Ready = "epic", "none", false }
	q := Question{Proposal: "I'll use CSV.", Ask: "CSV or JSON?", Options: []Option{{Choice: "CSV", Consequence: "opens in a sheet"}, {Choice: "JSON", Consequence: "scripts read it"}}, Pick: "A", Why: "people asked for sheets."}
	asks := func(n int) func(*PlannedBead) {
		return func(b *PlannedBead) {
			b.Ready, b.Questions = false, nil
			for range n {
				b.Questions = append(b.Questions, q)
			}
		}
	}
	cases := []struct {
		name string
		p    Plan
		want string
	}{
		{"epic with children", Plan{Beads: []PlannedBead{bead("e", epic), bead("a", func(b *PlannedBead) { b.Parent = "e" }),
			bead("b", func(b *PlannedBead) { b.Parent = "e"; b.Deps = []string{"a"} })}}, ""},
		{"groom", Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) { b.ID = "b-1"; b.Title = "Old one" })}}, ""},
		{"existing parent and dep", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Parent = "e-1"; b.Deps = []string{"b-1"} })}}, ""},
		{"not ready may lack the bar", Plan{Beads: []PlannedBead{bead("a", asks(1), func(b *PlannedBead) { b.Criteria, b.Design = nil, "" })}}, ""},
		{"not ready asks nothing", Plan{Beads: []PlannedBead{bead("a", asks(0))}}, "asks the lead what would make it ready"},
		{"ready asks", Plan{Beads: []PlannedBead{bead("a", asks(1), func(b *PlannedBead) { b.Ready = true })}}, "a ready bead asks nothing"},
		{"too many questions", Plan{Beads: []PlannedBead{bead("a", asks(6))}}, "at most 5"},
		{"a question in code", Plan{Beads: []PlannedBead{bead("a", asks(1), func(b *PlannedBead) {
			b.Questions[0].Proposal = "I'll call parseFlags()."
		})}}, "reads as code"},
		{"an option that parks", Plan{Beads: []PlannedBead{bead("a", asks(1), func(b *PlannedBead) {
			b.Questions[0].Options = []Option{{Choice: "Park it", Consequence: "later", Then: ThenPark}, {Choice: "Plan it again", Consequence: "x"}}
		})}}, ""},
		{"an option that closes", Plan{Beads: []PlannedBead{bead("a", asks(1), func(b *PlannedBead) {
			b.Questions[0].Options = []Option{{Choice: "Close it", Consequence: "done by #143", Then: ThenClose}, {Choice: "Plan it again", Consequence: "x"}}
		})}}, ""},
		{"two options that close", Plan{Beads: []PlannedBead{bead("a", asks(1), func(b *PlannedBead) {
			b.Questions[0].Options = []Option{{Choice: "Close it", Consequence: "done", Then: ThenClose}, {Choice: "Add a test", Consequence: "x", Then: ThenClose}}
		})}}, "another option already does close"},
		{"an option with no such effect", Plan{Beads: []PlannedBead{bead("a", asks(1), func(b *PlannedBead) {
			b.Questions[0].Options = []Option{{Choice: "Ship it", Consequence: "x", Then: "ship"}, {Choice: "Wait", Consequence: "y"}}
		})}}, "neither park nor close"},
		{"groom being replanned", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-5" })}}, "being replanned"},
		{"filed twice", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Title = "old ONE" })}}, "already filed as b-1"},
		{"duplicate key", Plan{Beads: []PlannedBead{bead("a"), bead("a", func(b *PlannedBead) { b.Title = "Other" })}}, `"a" is used twice`},
		{"duplicate title", Plan{Beads: []PlannedBead{bead("a"), bead("b", func(b *PlannedBead) { b.Title = "Do a" })}}, "in the plan twice"},
		{"groom unknown", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-9" })}}, "no bead b-9"},
		{"groom busy", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-2" })}}, "nobody is working on"},
		{"groom selected work", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-4" })}}, "was selected"},
		{"groom past planning", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-3" })}}, "was selected"},
		{"ready without criteria", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Criteria = nil })}}, "needs acceptance criteria"},
		{"ready without out of scope", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Design = "x.go" })}}, "out of scope"},
		{"advanced", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) {
			b.Advanced, b.Design = true, "x.go.\n  advanced: the lock order spans packages.\nOut of scope: y."
		})}}, ""},
		{"advanced without a reason", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Advanced = true })}}, "starting 'Advanced:'"},
		{"advanced in the middle of a line", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Advanced, b.Design = true, "x.go. Advanced: hard. Out of scope: y." })}}, "starting 'Advanced:'"},
		{"advanced epic", Plan{Beads: []PlannedBead{bead("e", epic, func(b *PlannedBead) { b.Advanced, b.Design = true, "Advanced: hard" })}}, "an epic never runs"},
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
		{"groom dep on existing parent", Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) { b.ID = "b-6"; b.Deps = []string{"e-1"} })}}, `/beads/0/deps/0: "e-1" is the bead's parent epic, not a dep`},
		{"groom dep on existing parent at index 1", Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) { b.ID = "b-6"; b.Deps = []string{"b-1", "e-1"} })}}, `/beads/0/deps/1: "e-1" is the bead's parent epic, not a dep`},
		{"groom dep on existing parent via plan key", Plan{Beads: []PlannedBead{
			bead("e", epic, func(b *PlannedBead) { b.ID = "e-1" }),
			bead("g", func(b *PlannedBead) { b.ID = "b-6"; b.Deps = []string{"e"} }),
		}}, `/beads/1/deps/0: "e" is the bead's parent epic, not a dep`},
		{"new bead dep on plan parent", Plan{Beads: []PlannedBead{
			bead("e", epic),
			bead("a", func(b *PlannedBead) { b.Parent = "e"; b.Deps = []string{"e"} }),
		}}, `/beads/1/deps/0: "e" is the bead's parent epic, not a dep`},
		{"new bead dep on existing parent", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Parent = "e-1"; b.Deps = []string{"e-1"} })}}, `/beads/0/deps/0: "e-1" is the bead's parent epic, not a dep`},
		{"groom dep on unrelated bead", Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) { b.ID = "b-6"; b.Deps = []string{"b-1"} })}}, ""},
		{"cycle", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.Deps = []string{"b"} }), bead("b", func(b *PlannedBead) { b.Deps = []string{"a"} })}}, "a → b → a"},
		{"adopt", Plan{Beads: []PlannedBead{bead("a")}, Adopt: &Adopt{Branch: "x", Key: "a"}}, ""},
		{"adopt unknown key", Plan{Beads: []PlannedBead{bead("a")}, Adopt: &Adopt{Branch: "x", Key: "q"}}, "not a key"},
		{"adopt not ready", Plan{Beads: []PlannedBead{bead("a", asks(1))}, Adopt: &Adopt{Branch: "x", Key: "a"}}, "must meet the bar"},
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

// Filing never selects: a ready bead is marked ready (and with the branch
// it adopts when selected), and never gets a stage.
func TestPlanGate(t *testing.T) {
	ready, notReady := bead("a"), bead("n", func(b *PlannedBead) { b.Ready = false })
	for _, tt := range []struct {
		name  string
		b     PlannedBead
		adopt string
		want  []string
	}{
		{"ready", ready, "", []string{beadtype.Ready}},
		{"ready, adopting", ready, "x", []string{beadtype.Ready, beadtype.AdoptLabel("x")}},
		{"not ready", notReady, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.b.Gate(tt.adopt)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Gate = %v, want %v", got, tt.want)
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

func TestPlanBody(t *testing.T) {
	q := Question{Proposal: "I'll use CSV.", Ask: "CSV or JSON?", Options: []Option{{Choice: "CSV"}, {Choice: "JSON"}}}
	b := bead("a", func(b *PlannedBead) {
		b.Description = "Export runs.\n\n## Open questions\n1. stale\n\n## Notes\nkeep"
		b.Questions = []Question{q}
	})
	want := "Export runs.\n\n## Notes\nkeep\n\n## Open questions\n\n1. CSV or JSON?\n   I'll use CSV.\n   A) CSV\n   B) JSON\n"
	if got := b.Body(); got != want {
		t.Errorf("body\n%q\nwant\n%q", got, want)
	}
	b.Questions = nil
	if got := b.Body(); got != "Export runs.\n\n## Notes\nkeep" {
		t.Errorf("body with no questions %q", got)
	}
}

func TestPlanLint(t *testing.T) {
	withDesc := func(d string) func(*PlannedBead) {
		return func(b *PlannedBead) { b.Description = d }
	}
	for _, tt := range []struct {
		name string
		p    Plan
		want []string
	}{
		{
			name: "starts with You get",
			p:    Plan{Beads: []PlannedBead{bead("a", withDesc("You get: faster exports.\nWatch out: nothing notable.\n\nDetail."))}},
		},
		{
			name: "leading whitespace before You get",
			p:    Plan{Beads: []PlannedBead{bead("a", withDesc("\n  You get: faster exports.\nWatch out: nothing notable."))}},
		},
		{
			name: "filed bead missing You get",
			p:    Plan{Beads: []PlannedBead{bead("a", withDesc("Internals first."))}},
			want: []string{`a: description does not start with "You get:"`},
		},
		{
			name: "You get not at the start",
			p:    Plan{Beads: []PlannedBead{bead("a", withDesc("Internals first.\nYou get: faster exports."))}},
			want: []string{`a: description does not start with "You get:"`},
		},
		{
			name: "groomed bead missing You get",
			p: Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) {
				b.ID = "b-1"
				b.Description = "Internals first."
			})}},
			want: []string{`b-1: description does not start with "You get:"`},
		},
		{
			name: "groomed bead starts with You get",
			p: Plan{Beads: []PlannedBead{bead("g", func(b *PlannedBead) {
				b.ID = "b-1"
				b.Description = "You get: clearer errors.\nWatch out: nothing notable."
			})}},
		},
		{
			name: "mixed plan warns only on missing",
			p: Plan{Beads: []PlannedBead{
				bead("ok", withDesc("You get: x.\nWatch out: nothing notable.")),
				bead("bad", withDesc("Details only.")),
			}},
			want: []string{`bad: description does not start with "You get:"`},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.p.Lint()
			if !slices.Equal(got, tt.want) {
				t.Errorf("Lint() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReplanScope(t *testing.T) {
	epic := func(b *PlannedBead) { b.Type, b.Size, b.Ready = "epic", "none", false }
	for _, tt := range []struct {
		name string
		p    Plan
		want string
	}{
		{"groom it", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-1" })}}, ""},
		{"split it", Plan{Beads: []PlannedBead{bead("e", epic, func(b *PlannedBead) { b.ID = "b-1" }),
			bead("x", func(b *PlannedBead) { b.Parent = "e" })}}, ""},
		{"leave it", Plan{Beads: []PlannedBead{bead("a")}}, "does not groom b-1"},
		{"groom another", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-1" }), bead("o", func(b *PlannedBead) { b.ID = "b-2" })}}, "groom only b-1"},
		{"file beside it", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-1" }), bead("x")}}, "goes under b-1"},
		{"adopt", Plan{Beads: []PlannedBead{bead("a", func(b *PlannedBead) { b.ID = "b-1" })}, Adopt: &Adopt{Branch: "x", Key: "a"}}, "adopts no branch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.p.ReplanScope("b-1")
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
}
