package pipeline

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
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
			for _, t := range AutoQueue(c.all, QueuePolicy{Slots: c.slots}, Turns{}) {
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
		{"later, refined", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.Ready, Refined}}, false, false},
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

func TestReadyInBacklog(t *testing.T) {
	ready := func(status string, labels ...string) beadtype.Bead {
		return beadtype.Bead{Type: "task", Status: status, Labels: append([]string{beadtype.Ready}, labels...)}
	}
	for _, c := range []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"open", ready(beadtype.StatusOpen), true},
		{"open, refined", ready(beadtype.StatusOpen, Refined), true},
		{"deferred", ready(beadtype.StatusDeferred), true},
		{"deferred, refined", ready(beadtype.StatusDeferred, Refined), false},
		{"in progress", ready(beadtype.StatusInProgress), false},
		{"blocked", ready(beadtype.StatusBlocked), false},
		{"closed", ready(beadtype.StatusClosed), false},
		{"open, not ready", beadtype.Bead{Type: "task", Status: beadtype.StatusOpen}, false},
		{"deferred, not ready", beadtype.Bead{Type: "task", Status: beadtype.StatusDeferred}, false},
		{"queued", ready(beadtype.StatusOpen, beadtype.StageImplement), false},
		{"taken", beadtype.Bead{Type: "task", Status: beadtype.StatusOpen, Assignee: "x", Labels: []string{beadtype.Ready}}, false},
		{"epic", beadtype.Bead{Type: "epic", Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready}}, false},
		{"pending plan edit", ready(beadtype.StatusOpen, PlanEditPending), false},
		{"set aside", ready(beadtype.StatusOpen, beadtype.SetAside), false},
		{"deferred, set aside", ready(beadtype.StatusDeferred, beadtype.SetAside), false},
		{"needs the lead", ready(beadtype.StatusOpen, beadtype.NeedsHuman), false},
		{"drop requested", ready(beadtype.StatusOpen, beadtype.DropRequested), false},
		{"with the planner", ready(beadtype.StatusOpen, beadtype.Replan), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ReadyInBacklog(&c.b); got != c.want {
				t.Errorf("ReadyInBacklog = %v, want %v", got, c.want)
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
		name           string
		all            []beadtype.Bead
		slots          int
		want, approval int
	}{
		{"empty", nil, 3, 3, 3},
		{"queued and shaped without approval needed count", []beadtype.Bead{shaped, risky, queued}, 3, 1, 2},
		{"two waiting on approval leave the queue free", []beadtype.Bead{risky, {ID: "r2", Status: "open", Labels: risky.Labels}, planner}, 2, 2, 0},
		{"approved risk counts", []beadtype.Bead{{Status: "open", Labels: []string{beadtype.Ready, Refined, "risk:security", "approved:security"}}}, 2, 1, 2},
		{"covered risk counts", []beadtype.Bead{{Status: "open", Labels: []string{beadtype.Ready, Refined, "risk:security", "covered:security"}}}, 2, 1, 2},
		{"started and unshaped do not", []beadtype.Bead{started, planner}, 3, 3, 3},
		{"never below zero", []beadtype.Bead{shaped, risky, queued}, 1, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := QueueRoom(c.all, QueuePolicy{Slots: c.slots}); got != c.want {
				t.Errorf("QueueRoom = %d, want %d", got, c.want)
			}
			if got := ApprovalRoom(c.all, c.slots); got != c.approval {
				t.Errorf("ApprovalRoom = %d, want %d", got, c.approval)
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

func TestSetAsideRemoves(t *testing.T) {
	base := []string{beadtype.Replan, RefineSent, QueueRequest}
	for _, c := range []struct {
		name   string
		labels []string
		want   []string
	}{
		{"not requested", []string{beadtype.Ready, Refined, "risk:security"}, base},
		{"requested, not shaped: refinement may shape it before the write", []string{beadtype.Ready, QueueRequest, "risk:security"}, append(slices.Clone(base), Refined)},
		{"requested, shaped, no risk", []string{beadtype.Ready, Refined, QueueRequest}, base},
		{"requested, shaped, risk approved", []string{beadtype.Ready, Refined, QueueRequest, "risk:security", "approved:security"}, base},
		{"requested, shaped with a risk to approve", []string{beadtype.Ready, Refined, QueueRequest, "risk:security"}, append(slices.Clone(base), Refined)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := beadtype.Bead{ID: "a", Labels: c.labels}
			if got := SetAsideRemoves(&b); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestPathHoldsInQueueRoom(t *testing.T) {
	holder := bead("holder", beadtype.StageReview)
	holder.Status = beadtype.StatusBlocked
	replayWritePaths(holder, []string{"shared.go"})
	queued := bead("queued", beadtype.StageImplement)
	replayWritePaths(queued, []string{"shared.go"})
	backlog := bead("backlog", "", beadtype.Ready, Refined)
	replayWritePaths(backlog, []string{"shared.go"})
	all := []beadtype.Bead{*holder, *queued, *backlog}
	for _, c := range []struct {
		name string
		q    QueuePolicy
		room int
	}{
		{name: "shadow uses the usual room", q: QueuePolicy{Slots: 1}},
		{name: "shared file leaves room to shape other work", q: QueuePolicy{Slots: 1, PathScheduling: true}, room: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := QueueRoom(all, c.q); got != c.room {
				t.Fatalf("room %d, want %d", got, c.room)
			}
		})
	}
	q := QueuePolicy{Slots: 1, PathScheduling: true}
	before := []beadtype.Bead{*holder, *queued, *bead("backlog", "")}
	writes := []RoundWrite{{ID: "backlog", Text: &beadtype.Spec{Title: backlog.Title}, Add: []string{beadtype.Ready, Refined}, WritePaths: []string{"shared.go"}}}
	if got, want := RoundFingerprint(before, writes, q, ""), Fingerprint(all, q, ""); got != want {
		t.Fatalf("replayed fingerprint %q, want %q", got, want)
	}
}
