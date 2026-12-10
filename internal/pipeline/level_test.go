package pipeline

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestLevel(t *testing.T) {
	goals := Goals{"export", "docs"}
	for _, c := range []struct {
		name, severity, goal string
		mainRed              bool
		want                 int
	}{
		{"broken, main red", "broken", "", true, 0},
		{"broken, main green: no check confirms it", "broken", "", false, 1},
		{"blocker", "blocker", "", false, 1},
		{"blocker beats the focus", "blocker", "export", false, 1},
		{"focus goal", "none", "export", false, 2},
		{"focus beats a workaround", "workaround", "export", false, 2},
		{"another goal", "none", "docs", false, 3},
		{"a workaround", "workaround", "", false, 3},
		{"a goal since removed", "none", "gone", false, 4},
		{"nothing", "none", "", false, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Level(c.severity, c.goal, goals, c.mainRed); got != c.want {
				t.Errorf("P%d, want P%d", got, c.want)
			}
		})
	}
	if Level("none", "export", nil, false) != 4 {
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
		{"pinned is left out", []beadtype.Bead{rated("a", 0, SeverityNone, PriorityPinned)}, false, map[string]int{}},
		{"rated", []beadtype.Bead{rated("a", 3, SeverityNone, GoalPrefix+"export")}, false, map[string]int{"a": 2}},
		{"takes the level of what it blocks", []beadtype.Bead{
			rated("dep", 4, SeverityNone),
			blocks(rated("top", 4, SeverityBlocker), "dep"),
		}, false, map[string]int{"dep": 1, "top": 1}},
		{"through a chain, and a cycle ends", []beadtype.Bead{
			blocks(rated("a", 4, SeverityNone), "c"),
			blocks(rated("b", 4, SeverityNone), "a"),
			blocks(rated("c", 4, SeverityNone, GoalPrefix+"export"), "b"),
		}, false, map[string]int{"a": 2, "b": 2, "c": 2}},
		{"an unrated or pinned dependent passes its own priority", []beadtype.Bead{
			rated("dep", 4, SeverityNone),
			blocks(rated("lead", 1), "dep"),
		}, false, map[string]int{"dep": 1}},
		{"a closed dependent passes nothing", []beadtype.Bead{
			rated("dep", 4, SeverityNone),
			func() beadtype.Bead {
				b := blocks(rated("done", 0, SeverityBroken), "dep")
				b.Status = "closed"
				return b
			}(),
		}, true, map[string]int{"dep": 4}},
		{"an epic's child takes its goal", []beadtype.Bead{
			{ID: "e", Type: "epic", Status: "open", Priority: 2, Labels: []string{SeverityNone, GoalPrefix + "export"}},
			func() beadtype.Bead { b := rated("c", 4, SeverityNone); b.Parent = "e"; return b }(),
			func() beadtype.Bead { b := rated("d", 4, SeverityNone, GoalPrefix+"docs"); b.Parent = "e"; return b }(),
		}, false, map[string]int{"e": 2, "c": 2, "d": 3}},
		{"main red makes broken P0", []beadtype.Bead{rated("a", 1, SeverityBroken)}, true, map[string]int{"a": 0}},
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
		{ID: "same", Status: "open", Priority: 2, Labels: []string{SeverityNone, GoalPrefix + "export"}},
		{ID: "moved", Status: "open", Priority: 2, Labels: []string{SeverityNone, GoalPrefix + "docs"}},
		{ID: "unrated", Status: "open", Priority: 0},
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
			b.Labels = []string{SeverityNone, GoalPrefix + goal}
		}
		return b
	}
	week := GoalIdleFor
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
