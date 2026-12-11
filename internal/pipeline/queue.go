package pipeline

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// The queue gives each priority level a fair share of the beads that join
// it: a level gets twice the turns of the level below whenever both have
// shaped beads waiting (P0 16, P1 8, P2 4, P3 2, P4 1 of every 31), a level
// with nothing waiting gives its turns away, and within a level the bead
// that came in first goes first. It is stride scheduling: each level keeps
// a pass (Turns), the level with the lowest pass takes the next turn, and
// its pass then moves on by its stride, 1<<priority. A bead's level is read
// when the turn is taken, so a relevel counts at once, and its place in its
// level is when it was filed, which never changes. A P4 at the front of its
// level is passed by at most 30 beads (16 + 8 + 4 + 2), at any number of
// slots: the queue holds at most one bead that could start per slot, and
// beads in it start in the order they were filed.

// Turns is the queue's stride state, kept for the repo between ticks.
type Turns struct {
	// Pass is each level's pass: the virtual time of its next turn.
	Pass [5]int64 `json:"pass"`
	// Now is the virtual time of the last turn taken. A level that had
	// nothing waiting starts no earlier than this when it has again, so it
	// cannot save up turns while idle.
	Now int64 `json:"now"`
}

// QueueStep is the stride of priority p: 1 for P0, doubling to 16 for P4.
func QueueStep(p int) int64 { return 1 << level(p) }

func level(p int) int { return min(max(p, 0), 4) }

// Take gives the next turn to one of the levels that have work waiting
// (waiting[p]), and returns it and the turns after it; -1 when none has.
func (t Turns) Take(waiting [5]bool) (int, Turns) {
	best := -1
	var at int64
	for p := range 5 {
		if !waiting[p] {
			continue
		}
		if pass := max(t.Pass[p], t.Now); best < 0 || pass < at {
			best, at = p, pass
		}
	}
	if best < 0 {
		return -1, t
	}
	t.Now = at
	t.Pass[best] = at + QueueStep(best)
	return best, t
}

// intakeOrder orders beads by when they were filed, then by id.
func intakeOrder(a, b *beadtype.Bead) int {
	return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
}

// AutoQueue picks the beads of all that join the queue now (Queueable, and
// not waiting on an open bead), a turn each by Turns, as many as the queue
// has room for: slots less the beads in it that could start. It returns
// them in the order taken, each with the turns after it.
func AutoQueue(all []beadtype.Bead, q QueuePolicy, t Turns) []Turn {
	open, in := notClosed(all), 0
	holders := q.holders(all)
	var levels [5][]*beadtype.Bead
	for i := range all {
		b := &all[i]
		if queued(b, open) {
			if !heldForAdmission(b, holders) {
				in++
			}
			continue
		}
		ready := Queueable(b) && !waitsOnOpen(b, open)
		if ready && !heldForAdmission(b, holders) {
			levels[level(b.Priority)] = append(levels[level(b.Priority)], b)
		}
	}
	for p := range levels {
		slices.SortFunc(levels[p], intakeOrder)
	}
	var out []Turn
	for range max(0, q.Slots-in) {
		var waiting [5]bool
		for p := range levels {
			waiting[p] = len(levels[p]) > 0
		}
		p, next := t.Take(waiting)
		if p < 0 {
			break
		}
		t = next
		out = append(out, Turn{ID: levels[p][0].ID, Turns: t})
		levels[p] = levels[p][1:]
	}
	return out
}

// Turn is one bead AutoQueue picked, and the queue's turns once it joined.
type Turn struct {
	ID    string
	Turns Turns
}
