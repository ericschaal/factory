package pipeline

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestLevel(t *testing.T) {
	goals := Goals{"export", "docs"}
	for _, c := range []struct {
		name        string
		urgent, bug bool
		goal        string
		mainRed     bool
		want        int
	}{
		{"urgent, main red", true, false, "", true, 0},
		{"urgent bug, main red", true, true, "", true, 0},
		{"urgent, main green: no check confirms it", true, false, "", false, 1},
		{"urgent beats the focus", true, false, "export", false, 1},
		{"focus goal", false, false, "export", false, 2},
		{"focus beats a bug", false, true, "export", false, 2},
		{"another goal", false, false, "docs", false, 3},
		{"a bug with no goal", false, true, "", false, 3},
		{"a goal since removed", false, false, "gone", false, 4},
		{"nothing", false, false, "", false, 4},
		{"not urgent, main red", false, false, "", true, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Level(c.urgent, c.bug, c.goal, goals, c.mainRed); got != c.want {
				t.Errorf("P%d, want P%d", got, c.want)
			}
		})
	}
	if Level(false, false, "export", nil, false) != 4 {
		t.Error("a goal with no brief counted")
	}
}

func TestLevels(t *testing.T) {
	rated := func(id string, prio int, labels ...string) beadtype.Bead {
		return beadtype.Bead{ID: id, Status: "open", Priority: prio, Labels: labels}
	}
	blocks := func(b beadtype.Bead, on ...string) beadtype.Bead {
		for _, id := range on {
			b.Dependencies = append(b.Dependencies, beadtype.Dep{DependsOn: id, Type: "blocks"})
		}
		return b
	}
	goals := Goals{"export", "docs"}
	for _, c := range []struct {
		name    string
		all     []beadtype.Bead
		mainRed bool
		want    map[string]int
	}{
		{"unrated keeps its priority, and is left out", []beadtype.Bead{rated("a", 1)}, false, map[string]int{}},
		{"urgent:maybe is not a rating", []beadtype.Bead{rated("a", 1, UrgentPrefix+"maybe")}, false, map[string]int{}},
		{"pinned is left out", []beadtype.Bead{rated("a", 0, UrgentNo, PriorityPinned)}, false, map[string]int{}},
		{"rated", []beadtype.Bead{rated("a", 3, UrgentNo, GoalPrefix+"export")}, false, map[string]int{"a": 2}},
		{"takes the level of what it blocks", []beadtype.Bead{
			rated("dep", 4, UrgentNo),
			blocks(rated("top", 4, UrgentYes), "dep"),
		}, false, map[string]int{"dep": 1, "top": 1}},
		{"through a chain, and a cycle ends", []beadtype.Bead{
			blocks(rated("a", 4, UrgentNo), "c"),
			blocks(rated("b", 4, UrgentNo), "a"),
			blocks(rated("c", 4, UrgentNo, GoalPrefix+"export"), "b"),
		}, false, map[string]int{"a": 2, "b": 2, "c": 2}},
		{"an unrated or pinned dependent passes its own priority", []beadtype.Bead{
			rated("dep", 4, UrgentNo),
			blocks(rated("lead", 1), "dep"),
		}, false, map[string]int{"dep": 1}},
		{"a closed dependent passes nothing", []beadtype.Bead{
			rated("dep", 4, UrgentNo),
			func() beadtype.Bead {
				b := blocks(rated("done", 0, UrgentYes), "dep")
				b.Status = "closed"
				return b
			}(),
		}, true, map[string]int{"dep": 4}},
		{"an epic's child takes its goal", []beadtype.Bead{
			{ID: "e", Type: "epic", Status: "open", Priority: 2, Labels: []string{UrgentNo, GoalPrefix + "export"}},
			func() beadtype.Bead { b := rated("c", 4, UrgentNo); b.Parent = "e"; return b }(),
			func() beadtype.Bead { b := rated("d", 4, UrgentNo, GoalPrefix+"docs"); b.Parent = "e"; return b }(),
		}, false, map[string]int{"e": 2, "c": 2, "d": 3}},
		{"main red makes urgent P0", []beadtype.Bead{rated("a", 1, UrgentYes)}, true, map[string]int{"a": 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Levels(c.all, goals, c.mainRed); !maps.Equal(got, c.want) {
				t.Errorf("%v, want %v", got, c.want)
			}
		})
	}
}

func TestRelevel(t *testing.T) {
	all := []beadtype.Bead{
		{ID: "same", Status: "open", Priority: 2, Labels: []string{UrgentNo, GoalPrefix + "export"}},
		{ID: "moved", Status: "open", Priority: 2, Labels: []string{UrgentNo, GoalPrefix + "docs"}},
		{ID: "unrated", Status: "open", Priority: 0},
		{ID: "maybe", Status: "open", Priority: 1, Labels: []string{UrgentPrefix + "maybe"}}, // not a rating: keeps P1
	}
	if got := Relevel(all, Goals{"export", "docs"}, false); !maps.Equal(got, map[string]int{"moved": 3}) {
		t.Errorf("%v", got)
	}
	// The lead makes docs the focus: both move at once.
	if got := Relevel(all, Goals{"docs", "export"}, false); !maps.Equal(got, map[string]int{"same": 3}) {
		t.Errorf("%v", got)
	}
}

func TestIdleGoals(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	brief := contract.Brief{Goals: []contract.Goal{{ID: "export"}, {ID: "docs"}, {ID: "speed"}}}
	bead := func(goal, status string, age time.Duration) beadtype.Bead {
		b := beadtype.Bead{Status: status, UpdatedAt: now.Add(-age)}
		if goal != "" {
			b.Labels = []string{UrgentNo, GoalPrefix + goal}
		}
		return b
	}
	week := GoalIdleFor
	// touched is a bead closed closed ago and written again touched ago.
	touched := func(goal string, closed, touched time.Duration) beadtype.Bead {
		b := bead(goal, beadtype.StatusClosed, touched)
		b.ClosedAt = now.Add(-closed)
		return b
	}
	for _, c := range []struct {
		name   string
		beads  []beadtype.Bead
		notYet map[string]time.Time
		want   []string
	}{
		{"never tagged", []beadtype.Bead{bead("", beadtype.StatusClosed, 2*week)}, nil, nil},
		{"still open", []beadtype.Bead{bead("export", beadtype.StatusClosed, 2*week), bead("export", beadtype.StatusOpen, 2*week)}, nil, nil},
		{"deferred counts as open", []beadtype.Bead{bead("export", beadtype.StatusClosed, 2*week), bead("export", beadtype.StatusDeferred, 2*week)}, nil, nil},
		{"closed under 7 days", []beadtype.Bead{bead("export", beadtype.StatusClosed, 2*week), bead("export", beadtype.StatusClosed, week-time.Hour)}, nil, nil},
		{"idle", []beadtype.Bead{bead("export", beadtype.StatusClosed, 2*week), bead("export", beadtype.StatusClosed, week)}, nil, []string{"export"}},
		{"closed long ago, cleaned up today", []beadtype.Bead{touched("export", 2*week, time.Hour)}, nil, []string{"export"}},
		{"closed under 7 days, by its close date", []beadtype.Bead{touched("export", week-time.Hour, time.Hour)}, nil, nil},
		{"a goal not in the brief", []beadtype.Bead{bead("gone", beadtype.StatusClosed, 2*week)}, nil, nil},
		{"in the brief's order", []beadtype.Bead{bead("speed", beadtype.StatusClosed, 2*week), bead("export", beadtype.StatusClosed, 2*week)}, nil, []string{"export", "speed"}},
		{"not yet under 7 days", []beadtype.Bead{bead("export", beadtype.StatusClosed, 3*week)}, map[string]time.Time{"export": now.Add(-week + time.Hour)}, nil},
		{"not yet 7 days ago", []beadtype.Bead{bead("export", beadtype.StatusClosed, 3*week)}, map[string]time.Time{"export": now.Add(-week)}, []string{"export"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, g := range IdleGoals(c.beads, brief, c.notYet, now) {
				got = append(got, g.ID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("idle %v, want %v", got, c.want)
			}
		})
	}
}

func TestWithoutGoal(t *testing.T) {
	brief := contract.Brief{Purpose: "p", Goals: []contract.Goal{{ID: "export"}, {ID: "docs"}, {ID: "speed"}}}
	for _, c := range []struct {
		name, id string
		ok       bool
		want     []string
	}{
		{"the focus: the next goal becomes it", "export", true, []string{"docs", "speed"}},
		{"another goal: the focus stays first", "docs", true, []string{"export", "speed"}},
		{"no such goal", "gone", false, []string{"export", "docs", "speed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := WithoutGoal(brief, c.id)
			if ok != c.ok || !slices.Equal(got.GoalIDs(), c.want) || got.Purpose != "p" {
				t.Errorf("%v, %v; want %v, %v", got.GoalIDs(), ok, c.want, c.ok)
			}
			if len(brief.Goals) != 3 {
				t.Error("changed the brief it was given")
			}
		})
	}
}

func TestRerateLabels(t *testing.T) {
	labels := []string{UrgentNo, "goal:sound-code", "risk:design", "covered:design", "risk:dependency"}
	for _, c := range []struct {
		name, stage, goal string
		add, remove       []string
	}{
		{"same goal keeps the cover", "", "sound-code", nil, nil},
		{"another goal ends it", "", "speed", []string{"goal:speed"}, []string{"goal:sound-code", "covered:design"}},
		{"no goal ends it", "", "", nil, []string{"goal:sound-code", "covered:design"}},
		{"queued, another goal: the mark stays", beadtype.StageImplement, "speed", []string{"goal:speed"}, []string{"goal:sound-code"}},
		{"in review, no goal: the mark stays", beadtype.StageReview, "", nil, []string{"goal:sound-code"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &beadtype.Bead{Labels: slices.Clone(labels)}
			if c.stage != "" {
				b.Labels = append(b.Labels, c.stage)
			}
			add, remove := RerateLabels(b, "no", c.goal)
			if !slices.Equal(add, c.add) || !slices.Equal(remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", add, remove, c.add, c.remove)
			}
		})
	}
}

// A bead that joined the queue with a risk its goal covered, and was then
// rated under another goal or none, was never allowed that risk by the
// lead: a review that finds it asks them, unless it quotes the new goal.
func TestReratedInFlightBeadRiskGoesToTheLead(t *testing.T) {
	speed := &contract.Goal{ID: "speed", Goal: "Make the board fast.", Done: "It loads in a second."}
	for _, c := range []struct {
		name string
		goal string
		in   *contract.Goal
		want string
	}{
		{"rated under no goal", "", nil, "Escalate"},
		{"rated under a goal that does not ask for it", "speed", speed, "Escalate"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &beadtype.Bead{Labels: []string{UrgentNo, "goal:sound-code", "risk:design", "covered:design", "risk:dependency", beadtype.StageReview}}
			add, remove := RerateLabels(b, "no", c.goal)
			b.Labels = append(slices.DeleteFunc(b.Labels, func(l string) bool { return slices.Contains(remove, l) }), add...)
			allowed := beadtype.LeadAllowed(b.Labels)
			if !slices.Equal(allowed, []string{"dependency"}) {
				t.Fatalf("lead allowed %v, want only dependency", allowed)
			}
			in := contract.ReviewInput{Round: 1, MaxRounds: 3, Allowed: allowed, Goal: c.in}
			rr, act := DecideReview(in, contract.Review{Verdict: "merge", Risks: []string{"design", "dependency"},
				Covered: contract.CoveredRisks{{Risk: "design", Quote: "restructure code that fights its model"}}})
			if got := describe(act); !strings.HasPrefix(got, c.want) || !slices.Equal(rr.NewRisks, []string{"design"}) {
				t.Errorf("got %s with new risks %v, want %s for design", got, rr.NewRisks, c.want)
			}
		})
	}
}

func TestCoveredRisks(t *testing.T) {
	s := State{Covered: []contract.Covered{{Risk: "design", Goal: "sound-code", Quote: "restructure code"}}}
	for _, c := range []struct {
		name   string
		labels []string
		want   int
	}{
		{"covered under its goal", []string{"goal:sound-code", "risk:design", "covered:design"}, 1},
		{"rated under another goal", []string{"goal:speed", "risk:design", "covered:design"}, 0},
		{"no longer marked covered", []string{"goal:sound-code", "risk:design"}, 0},
		{"no longer named", []string{"goal:sound-code", "covered:design"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &beadtype.Bead{Labels: c.labels}
			if got := CoveredRisks(b, s); len(got) != c.want {
				t.Errorf("covered %v, want %d", got, c.want)
			}
		})
	}
}

func TestStaleCovered(t *testing.T) {
	sound := contract.Goal{ID: "sound-code", Goal: "Restructure code that fights its model.", Done: "No append-only workarounds."}
	speed := contract.Goal{ID: "speed", Goal: "Make the board fast.", Done: "It loads in a second."}
	covered := []string{"goal:sound-code", "risk:design", "covered:design"}
	design := []contract.Covered{{Risk: "design", Goal: "sound-code", Quote: "restructure code"}}
	for _, c := range []struct {
		name    string
		status  string
		labels  []string
		covered []contract.Covered
		goals   []contract.Goal
		want    []string
	}{
		{"quote still present: kept", beadtype.StatusOpen, covered, design, []contract.Goal{speed, sound}, nil},
		{"quote in the done line: kept", beadtype.StatusOpen, covered,
			[]contract.Covered{{Risk: "design", Goal: "sound-code", Quote: "append-only workarounds"}}, []contract.Goal{sound}, nil},
		{"goal reworded, the quote is gone: removed", beadtype.StatusOpen, covered, design,
			[]contract.Goal{{ID: "sound-code", Goal: "Keep the code sound.", Done: sound.Done}}, []string{"covered:design"}},
		{"goal removed from the brief: removed", beadtype.StatusOpen, covered, design, []contract.Goal{speed}, []string{"covered:design"}},
		{"no goals left: removed", beadtype.StatusDeferred, covered, design, nil, []string{"covered:design"}},
		{"only the stale one of two: removed", beadtype.StatusOpen, append(slices.Clone(covered), "risk:dependency", "covered:dependency"),
			append(slices.Clone(design), contract.Covered{Risk: "dependency", Goal: "sound-code", Quote: "add a dependency"}),
			[]contract.Goal{sound}, []string{"covered:dependency"}},
		{"a bead with a stage, goal reworded: kept", beadtype.StatusOpen, append(slices.Clone(covered), beadtype.StageImplement), design, []contract.Goal{speed}, nil},
		{"in review, goal removed: kept", beadtype.StatusInProgress, append(slices.Clone(covered), beadtype.StageReview), design, nil, nil},
		{"closed: kept", beadtype.StatusClosed, covered, design, nil, nil},
		{"no covered risks: nothing", beadtype.StatusOpen, []string{"goal:sound-code", "risk:design"}, nil, nil, nil},
		{"a risk the lead approved: nothing", beadtype.StatusOpen, []string{"goal:sound-code", "risk:design", "approved:design"}, design, nil, nil},
		{"no state read for it: kept", beadtype.StatusOpen, covered, nil, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			all := []beadtype.Bead{{ID: "f-1", Status: c.status, Labels: c.labels}, {ID: "f-2", Status: beadtype.StatusOpen}}
			states := map[string]State{}
			if c.covered != nil {
				states["f-1"] = State{Covered: c.covered}
			}
			got := StaleCovered(all, states, contract.Brief{Goals: c.goals})
			if !slices.Equal(got["f-1"], c.want) || len(got["f-2"]) != 0 || len(got) > 1 {
				t.Fatalf("remove %v, want %v for f-1 only", got, c.want)
			}
			// What the write leaves: the board asks for the Approve.
			b := all[0]
			b.Labels = slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return slices.Contains(got["f-1"], l) })
			for _, l := range c.want {
				risk := strings.TrimPrefix(l, "covered:")
				if !slices.Contains(beadtype.Unapproved(b.Labels), risk) {
					t.Errorf("%s is not left to approve: %v", risk, b.Labels)
				}
				for _, cr := range CoveredRisks(&b, states["f-1"]) {
					if string(cr.Risk) == risk {
						t.Errorf("%s is still listed as covered", risk)
					}
				}
			}
		})
	}
}

// A shaped bead whose only risk its goal covers joins the queue by itself,
// and the board shows the cover instead of asking for an Approve.
func TestCoveredRiskNeedsNoApprove(t *testing.T) {
	labels := []string{beadtype.Ready, Refined, "size:s", "goal:sound-code", "risk:design", "covered:design"}
	b := &beadtype.Bead{ID: "f-1", Title: "t", Type: "task", Status: beadtype.StatusOpen, Labels: labels,
		Description: "d", Design: "Out of scope: x", AcceptanceCriteria: "- [ ] c"}
	if !Queueable(b) {
		t.Fatal("a bead whose risk its goal covers does not join the queue")
	}
	s := State{Covered: []contract.Covered{{Risk: "design", Goal: "sound-code", Quote: "restructure code"}}}
	v := boardWith(b, ColQueued, s, true, false, time.Time{})
	if len(v.ToApprove) != 0 || len(v.Covered) != 1 || v.Covered[0].Goal != "sound-code" || v.Covered[0].Quote != "restructure code" || !strings.Contains(v.Covered[0].Risk, "restructures code") {
		t.Errorf("board %+v, want nothing to approve and the cover with its goal and words", v)
	}
	b.Labels = append(b.Labels, "risk:dependency")
	if Queueable(b) || !slices.Equal(beadtype.Unapproved(b.Labels), []string{"dependency"}) {
		t.Errorf("a risk no goal covers must wait for the lead: unapproved %v", beadtype.Unapproved(b.Labels))
	}
}

// A plan or refinement record that writes the spec sets the risks its goal
// covers; any other record leaves them.
func TestStepCovered(t *testing.T) {
	cov := []contract.Covered{{Risk: "design", Goal: "sound-code", Quote: "restructure code"}}
	s := Step(State{}, Event{Record: &runrec.Doc{Skill: runrec.SkillRefine, Mode: "ready", Covered: cov}})
	if len(s.Covered) != 1 {
		t.Fatalf("covered %v after a ready record", s.Covered)
	}
	if s = Step(s, Event{Record: &runrec.Doc{Skill: runrec.SkillPlan, Mode: "select"}}); len(s.Covered) != 1 {
		t.Errorf("the lead's Queue it dropped the cover")
	}
	if s = Step(s, Event{Record: &runrec.Doc{Skill: runrec.SkillRefine, Mode: "update"}}); len(s.Covered) != 0 {
		t.Errorf("covered %v after a spec that covers none", s.Covered)
	}
}
