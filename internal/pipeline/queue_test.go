package pipeline

import (
	"fmt"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// sim is a repo's queue: shaped beads arrive, join the queue by AutoQueue
// while it has room, and start one at a time by Schedule, each finishing
// before the next starts.
type sim struct {
	t     *testing.T
	slots int
	all   []beadtype.Bead
	turns Turns
	n     int
}

// arrive files a shaped bead at priority p.
func (q *sim) arrive(p int) string {
	q.n++
	q.all = append(q.all, beadtype.Bead{ID: fmt.Sprintf("b-%03d", q.n), Type: "task", Status: beadtype.StatusOpen, Priority: p,
		Labels: []string{beadtype.Ready, Refined}, CreatedAt: time.Date(2026, 12, 1, 0, q.n, 0, 0, time.UTC)})
	return q.all[len(q.all)-1].ID
}

func (q *sim) bead(id string) *beadtype.Bead {
	for i := range q.all {
		if q.all[i].ID == id {
			return &q.all[i]
		}
	}
	q.t.Fatalf("no bead %s", id)
	return nil
}

// step lets beads join the queue, starts the first one Schedule picks,
// finishes it, and returns it.
func (q *sim) step() (string, int) {
	q.t.Helper()
	for _, t := range AutoQueue(q.all, QueuePolicy{Slots: q.slots}, q.turns) {
		b := q.bead(t.ID)
		b.Labels = []string{beadtype.StageImplement}
		q.turns = t.Turns
	}
	var cands []Candidate
	for i := range q.all {
		if b := &q.all[i]; b.Status == beadtype.StatusOpen && b.Stage() == beadtype.StageImplement {
			cands = append(cands, Candidate{Bead: b, Start: Start{Mode: "new"}})
		}
	}
	got := Schedule(cands, nil, Slots{Global: 1, Repo: 1})
	if len(got) == 0 {
		q.t.Fatal("nothing started")
	}
	got[0].Bead.Status = beadtype.StatusClosed
	return got[0].Bead.ID, got[0].Bead.Priority
}

func TestQueueFairShare(t *testing.T) {
	for _, slots := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("%d slots", slots), func(t *testing.T) {
			q := &sim{t: t, slots: slots}
			for range 100 {
				for p := range 5 {
					q.arrive(p)
				}
			}
			got := map[int]int{}
			for range 31 * 3 {
				_, p := q.step()
				got[p]++
			}
			want := map[int]int{0: 48, 1: 24, 2: 12, 3: 6, 4: 3}
			for p, n := range want {
				if d := got[p] - n; d < -slots || d > slots {
					t.Errorf("P%d started %d of 93, want %d±%d (all: %v)", p, got[p], n, slots, got)
				}
			}
		})
	}
}

func TestQueueEmptyLevelGivesItsTurns(t *testing.T) {
	q := &sim{t: t, slots: 1}
	for range 10 {
		q.arrive(2)
		q.arrive(4)
	}
	got := map[int]int{}
	for range 5 {
		_, p := q.step()
		got[p]++
	}
	if got[2] != 4 || got[4] != 1 {
		t.Errorf("P2 and P4 only: %v, want 4 P2 for each P4", got)
	}
}

// With new work of every other level arriving as fast as it starts, and
// beads relevelled on the way, a P4 at the front of its level is passed by
// at most 30 beads that came after it, at one slot or more.
func TestQueueP4Bound(t *testing.T) {
	for _, slots := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("%d slots", slots), func(t *testing.T) {
			q := &sim{t: t, slots: slots}
			p4 := q.arrive(4)
			for p := range 4 {
				q.arrive(p)
			}
			passed := 0
			for {
				id, p := q.step()
				if id == p4 {
					break
				}
				passed++
				if passed > 30 {
					t.Fatalf("the P4 was passed by more than 30 beads")
				}
				refill := q.arrive(p) // the level it left fills again
				if passed == 5 {
					q.bead(refill).Priority = 0 // a relevel mid-stream
				}
			}
			t.Logf("passed by %d", passed)
			if slots == 1 && passed < 4 {
				t.Errorf("passed by %d, want the higher levels to go first", passed)
			}
		})
	}
}

// A level that had nothing waiting saves up no turns: when work comes, it
// starts from the queue's time, not from where it stopped.
func TestTurnsIdleLevelSavesNothing(t *testing.T) {
	var tr Turns
	for range 20 {
		_, tr = tr.Take([5]bool{0: true})
	}
	got := map[int]int{}
	for range 15 {
		var p int
		p, tr = tr.Take([5]bool{0: true, 4: true})
		got[p]++
	}
	if got[4] > 1 {
		t.Errorf("P4 took %d of 15 turns after idling, want at most 1: %v", got[4], got)
	}
	if p, _ := tr.Take([5]bool{}); p != -1 {
		t.Errorf("a turn with nothing waiting went to P%d", p)
	}
}

// A shaped bead that waits on another keeps its place: once free, it joins
// before beads of its level filed after it.
func TestQueueBlockedKeepsPlace(t *testing.T) {
	q := &sim{t: t, slots: 1}
	q.all = append(q.all, beadtype.Bead{ID: "dep", Status: beadtype.StatusOpen})
	old := q.arrive(2)
	q.bead(old).Dependencies = []beadtype.Dep{{DependsOn: "dep", Type: "blocks"}}
	for range 3 {
		q.arrive(2)
	}
	for range 3 {
		if id, _ := q.step(); id == old {
			t.Fatal("a blocked bead started")
		}
	}
	newer := q.arrive(2)
	q.bead("dep").Status = beadtype.StatusClosed
	if id, _ := q.step(); id != old {
		t.Errorf("started %s, want the unblocked bead %s before %s", id, old, newer)
	}
}
