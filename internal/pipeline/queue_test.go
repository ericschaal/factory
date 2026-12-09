package pipeline

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// sim is a queue: beads that are given places as they arrive and start
// lowest tag first, one at a time.
type sim struct {
	t   *testing.T
	all []beadtype.Bead
	n   int
}

func (q *sim) put(i int, s State) {
	q.t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		q.t.Fatal(err)
	}
	q.all[i].Metadata = map[string]json.RawMessage{beadtype.MetaKey: raw}
}

// arrive files a ready bead at priority p and places it, as the tick does.
func (q *sim) arrive(p int) string {
	q.n++
	b := beadtype.Bead{ID: fmt.Sprintf("b-%03d", q.n), Status: beadtype.StatusOpen, Priority: p, Labels: []string{beadtype.Ready}}
	q.all = append(q.all, b)
	place := NewPlace(q.all, QueueClock(q.all), &q.all[len(q.all)-1])
	q.put(len(q.all)-1, State{V: StateVersion, Place: &place})
	return b.ID
}

// start starts the waiting bead with the lowest tag, ties by id, and
// returns it; blocked beads are skipped.
func (q *sim) start(blocked ...string) (string, int) {
	q.t.Helper()
	best := -1
	var bt int64
	for i := range q.all {
		b := &q.all[i]
		s, _, _ := LoadState(b)
		if !InQueue(b) || slices.Contains(blocked, b.ID) {
			continue
		}
		if best < 0 || s.Place.Tag < bt || s.Place.Tag == bt && b.ID < q.all[best].ID {
			best, bt = i, s.Place.Tag
		}
	}
	if best < 0 {
		q.t.Fatal("nothing waits")
	}
	b := &q.all[best]
	b.Labels = []string{beadtype.StageImplement}
	b.Assignee = "factory-run"
	return b.ID, b.Priority
}

func TestQueueFairShare(t *testing.T) {
	q := &sim{t: t}
	for range 40 {
		for p := range 5 {
			q.arrive(p)
		}
	}
	got := map[int]int{}
	for range 31 {
		_, p := q.start()
		got[p]++
	}
	want := map[int]int{0: 16, 1: 8, 2: 4, 3: 2, 4: 1}
	for p, n := range want {
		if got[p] != n {
			t.Errorf("P%d started %d of 31, want %d (all: %v)", p, got[p], n, got)
		}
	}
}

func TestQueueEmptyLevelGivesItsTurns(t *testing.T) {
	q := &sim{t: t}
	for range 10 {
		q.arrive(2)
		q.arrive(4)
	}
	got := map[int]int{}
	for range 5 {
		_, p := q.start()
		got[p]++
	}
	if got[2] != 4 || got[4] != 1 {
		t.Errorf("P2 and P4 only: %v, want 4 P2 for each P4", got)
	}
}

// At one slot, with new work of every other level arriving as fast as it
// starts, a P4 at the front of its level is passed by at most 30 beads that
// came after it.
func TestQueueP4BoundAtOneSlot(t *testing.T) {
	q := &sim{t: t}
	for p := range 4 {
		q.arrive(p)
	}
	p4 := q.arrive(4)
	passed := 0
	for {
		id, p := q.start()
		if id == p4 {
			break
		}
		passed++
		if passed > 30 {
			t.Fatalf("the P4 was passed by more than 30 beads")
		}
		q.arrive(p) // the level it left fills again
	}
	t.Logf("passed by %d", passed)
	if passed < 15 {
		t.Errorf("passed by %d, want the higher levels to go first", passed)
	}
}

// A bead blocked while the queue drains keeps its place: it starts before
// newcomers at its level once unblocked.
func TestQueueBlockedKeepsPlace(t *testing.T) {
	q := &sim{t: t}
	old := q.arrive(2)
	for range 6 {
		q.arrive(2)
	}
	for range 6 {
		q.start(old)
	}
	newer := q.arrive(2)
	if id, _ := q.start(); id != old {
		t.Errorf("started %s, want the blocked bead %s before %s", id, old, newer)
	}
}

func TestNeedsPlace(t *testing.T) {
	ready := beadtype.Bead{Status: beadtype.StatusOpen, Priority: 2, Labels: []string{beadtype.Ready}}
	at := func(p int) State { return State{Place: &runrec.Place{Tag: 4, Priority: p}} }
	with := func(b beadtype.Bead, f func(*beadtype.Bead)) beadtype.Bead { f(&b); return b }
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		s    State
		want bool
	}{
		{"ready, no place", ready, State{}, true},
		{"ready, placed", ready, at(2), false},
		{"priority changed", ready, at(3), true},
		{"parked and ready keeps its place", with(ready, func(b *beadtype.Bead) { b.Status = beadtype.StatusDeferred }), State{}, true},
		{"not ready", with(ready, func(b *beadtype.Bead) { b.Labels = nil }), State{}, false},
		{"selected, not started", with(ready, func(b *beadtype.Bead) { b.Labels = []string{beadtype.StageImplement} }), State{}, true},
		{"started", with(ready, func(b *beadtype.Bead) { b.Labels, b.Assignee = []string{beadtype.StageImplement}, "run" }), State{}, false},
		{"being dropped", with(ready, func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.DropRequested) }), State{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := NeedsPlace(&tt.b, tt.s); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
