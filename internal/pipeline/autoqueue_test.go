package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestAutoQueue(t *testing.T) {
	shaped := func(id string, filed int, f ...func(*beadtype.Bead)) beadtype.Bead {
		b := beadtype.Bead{ID: id, Type: "task", Status: "open", Priority: 2, Labels: []string{beadtype.Ready, Refined},
			CreatedAt: time.Date(2026, 12, 1, filed, 0, 0, 0, time.UTC)}
		for _, fn := range f {
			fn(&b)
		}
		return b
	}
	in := beadtype.Bead{ID: "q", Status: "open", Labels: []string{beadtype.StageImplement}}
	waits := func(b *beadtype.Bead) { b.Dependencies = []beadtype.Dep{{DependsOn: "open-dep", Type: "blocks"}} }
	dep := beadtype.Bead{ID: "open-dep", Status: "open"}
	label := func(l string) func(*beadtype.Bead) { return func(b *beadtype.Bead) { b.Labels = append(b.Labels, l) } }
	prio := func(p int) func(*beadtype.Bead) { return func(b *beadtype.Bead) { b.Priority = p } }
	for _, c := range []struct {
		name  string
		all   []beadtype.Bead
		slots int
		want  string
	}{
		{"first filed first, as many as room", []beadtype.Bead{shaped("b", 8), shaped("a", 4), shaped("c", 12)}, 2, "a,b"},
		{"fair share across levels", []beadtype.Bead{shaped("p4", 1, prio(4)), shaped("p0a", 2, prio(0)), shaped("p0b", 3, prio(0))}, 3, "p0a,p4,p0b"},
		{"queued beads take room", []beadtype.Bead{in, shaped("a", 4), shaped("b", 8)}, 2, "a"},
		{"a queued bead waiting on another takes none", []beadtype.Bead{dep, func() beadtype.Bead { b := in; waits(&b); return b }(), shaped("a", 4)}, 1, "a"},
		{"full", []beadtype.Bead{in, shaped("a", 4)}, 1, ""},
		{"a risk waits for the lead", []beadtype.Bead{shaped("a", 4, label("risk:security")), shaped("b", 8)}, 2, "b"},
		{"an approved risk takes its turn", []beadtype.Bead{shaped("a", 4, label("risk:security"), label("approved:security")), shaped("b", 8)}, 2, "a,b"},
		{"one risk approved, one not", []beadtype.Bead{shaped("a", 4, label("risk:security"), label("approved:security"), label("risk:dependency"))}, 1, ""},
		{"not shaped by refinement", []beadtype.Bead{shaped("a", 4, func(b *beadtype.Bead) { b.Labels = []string{beadtype.Ready} })}, 1, ""},
		{"set aside", []beadtype.Bead{shaped("a", 4, label(beadtype.SetAside))}, 1, ""},
		{"later", []beadtype.Bead{shaped("a", 4, func(b *beadtype.Bead) { b.Status = "deferred" })}, 1, ""},
		{"waits on an open bead", []beadtype.Bead{dep, shaped("a", 4, waits)}, 1, ""},
		{"adopts a branch", []beadtype.Bead{shaped("a", 4, label("adopt:feature"))}, 1, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ids []string
			for _, t := range AutoQueue(c.all, c.slots, Turns{}) {
				ids = append(ids, t.ID)
			}
			if got := strings.Join(ids, ","); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestShapedUnrefined(t *testing.T) {
	for _, c := range []struct {
		name              string
		b                 beadtype.Bead
		shaped, unrefined bool
	}{
		{"refined", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready, Refined}}, true, false},
		{"ready, not refined yet", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready}}, false, true},
		{"sent to refinement", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready, RefineSent}}, false, true},
		{"queued", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, false, false},
		{"queued, refined", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready, Refined, beadtype.StageImplement}}, false, false},
		{"not ready", beadtype.Bead{Status: "open"}, false, false},
		{"later", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.Ready}}, false, false},
		{"set aside", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready, beadtype.SetAside}}, false, false},
		{"taken", beadtype.Bead{Status: "open", Assignee: "x", Labels: []string{beadtype.Ready}}, false, false},
		{"epic", beadtype.Bead{Status: "open", Type: "epic", Labels: []string{beadtype.Ready}}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Shaped(&c.b); got != c.shaped {
				t.Errorf("Shaped = %v, want %v", got, c.shaped)
			}
			if got := Unrefined(&c.b); got != c.unrefined {
				t.Errorf("Unrefined = %v, want %v", got, c.unrefined)
			}
		})
	}
}

func TestQueueRoom(t *testing.T) {
	shaped := beadtype.Bead{ID: "s", Status: "open", Labels: []string{beadtype.Ready, Refined}}
	risky := beadtype.Bead{ID: "r", Status: "open", Labels: []string{beadtype.Ready, Refined, "risk:security"}}
	queued := beadtype.Bead{ID: "q", Status: "open", Labels: []string{beadtype.StageImplement}}
	started := beadtype.Bead{ID: "x", Status: "in_progress", Assignee: "run", Labels: []string{beadtype.StageImplement}}
	planner := beadtype.Bead{ID: "p", Status: "open", Labels: []string{beadtype.Ready}}
	for _, c := range []struct {
		name  string
		all   []beadtype.Bead
		slots int
		want  int
	}{
		{"empty", nil, 3, 3},
		{"queued and shaped count, a risk too", []beadtype.Bead{shaped, risky, queued}, 3, 0},
		{"started and unshaped do not", []beadtype.Bead{started, planner}, 3, 3},
		{"never below zero", []beadtype.Bead{shaped, risky, queued}, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := QueueRoom(c.all, c.slots); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestRequested(t *testing.T) {
	bead := func(id string, labels ...string) beadtype.Bead {
		return beadtype.Bead{ID: id, Type: "task", Status: "open", Labels: labels}
	}
	for _, c := range []struct {
		name string
		all  []beadtype.Bead
		want string
	}{
		{"shaped with the request joins", []beadtype.Bead{bead("a", beadtype.Ready, Refined, QueueRequest)}, "a"},
		{"shaped without it waits its turn", []beadtype.Bead{bead("a", beadtype.Ready, Refined)}, ""},
		{"not shaped yet", []beadtype.Bead{bead("a", QueueRequest), bead("b", beadtype.Ready, QueueRequest)}, ""},
		{"a risk to approve waits for the lead", []beadtype.Bead{bead("a", beadtype.Ready, Refined, QueueRequest, "risk:security")}, ""},
		{"an approved risk joins", []beadtype.Bead{bead("a", beadtype.Ready, Refined, QueueRequest, "risk:security", "approved:security")}, "a"},
		{"waiting on an answer", []beadtype.Bead{bead("a", beadtype.Ready, Refined, QueueRequest, beadtype.NeedsHuman)}, ""},
		{"queued already", []beadtype.Bead{bead("a", Refined, QueueRequest, beadtype.StageImplement)}, ""},
		{"adopts a branch", []beadtype.Bead{bead("a", beadtype.Ready, Refined, QueueRequest, "adopt:feature")}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := strings.Join(Requested(c.all), ","); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestRequestable(t *testing.T) {
	later := func(f func(*beadtype.Bead, *State)) (*beadtype.Bead, State) {
		b := &beadtype.Bead{ID: "a", Type: "task", Status: beadtype.StatusDeferred, Labels: []string{beadtype.SetAside}}
		var s State
		if f != nil {
			f(b, &s)
		}
		return b, s
	}
	for _, c := range []struct {
		name string
		f    func(*beadtype.Bead, *State)
		want bool
	}{
		{"not now", nil, true},
		{"set aside, open", func(b *beadtype.Bead, _ *State) { b.Status = beadtype.StatusOpen }, true},
		{"deferred only", func(b *beadtype.Bead, _ *State) { b.Labels = nil }, true},
		{"not in Later", func(b *beadtype.Bead, _ *State) { b.Status, b.Labels = beadtype.StatusOpen, nil }, false},
		{"an epic", func(b *beadtype.Bead, _ *State) { b.Type = "epic" }, false},
		{"held", func(b *beadtype.Bead, _ *State) { b.Assignee = "run" }, false},
		{"with the planner", func(b *beadtype.Bead, _ *State) { b.Labels = append(b.Labels, beadtype.Replan) }, false},
		{"waits for an answer", func(b *beadtype.Bead, _ *State) { b.Labels = append(b.Labels, beadtype.NeedsHuman) }, false},
		{"being dropped", func(b *beadtype.Bead, _ *State) { b.Labels = append(b.Labels, beadtype.DropRequested) }, false},
		{"the planner's questions", func(_ *beadtype.Bead, s *State) { s.Planning = make([]contract.Question, 1) }, false},
		{"a failed replan", func(_ *beadtype.Bead, s *State) { s.ReplanFailed = "no" }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Requestable(later(c.f)); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
