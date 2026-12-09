package pipeline

import (
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// The queue gives each priority level a fair share of the starts: a level
// gets twice the starts of the level below it whenever both have work
// waiting (P0 16, P1 8, P2 4, P3 2, P4 1 of every 31), a level with nothing
// waiting gives its turns away, and within a level it is first come, first
// served. It is start-time fair queuing: a waiting bead holds a tag, new work
// starts lowest tag first, and a bead's tag is one step past the later of
// the queue's clock and the last bead waiting at its level. A step is
// 1<<priority, so a P4 at the front of its level is passed by at most 30
// beads that came after it (16 + 8 + 4 + 2), at any number of slots.

// QueueStep is the tag step of priority p: 1 for P0, doubling to 16 for P4.
func QueueStep(p int) int64 { return 1 << min(max(p, 0), 4) }

// InQueue reports whether b waits in the queue: ready and not yet given a
// stage, parked or not, or given stage:implement and not started.
func InQueue(b *beadtype.Bead) bool {
	if b.Status == beadtype.StatusClosed || b.Type == "epic" || b.Assignee != "" || b.Has(beadtype.DropRequested) {
		return false
	}
	switch b.Stage() {
	case "":
		return b.Has(beadtype.Ready)
	case beadtype.StageImplement:
		return true
	}
	return false
}

// started reports whether b, with place p, has left the queue for good: a
// run took it, it is past stage:implement, or it closed with a PR.
func started(b *beadtype.Bead, s State) bool {
	switch {
	case s.Place == nil || InQueue(b):
		return false
	case b.Status == beadtype.StatusClosed:
		return s.PR != ""
	}
	return b.Assignee != "" || beadtype.InPipeline(b.Stage())
}

// QueueClock is the queue's clock: the highest tag of a bead that started.
// It never goes back, as started beads stay started, so work that was
// blocked a long time keeps its place against newcomers.
func QueueClock(all []beadtype.Bead) int64 {
	var v int64
	for i := range all {
		s, _, err := LoadState(&all[i])
		if err == nil && started(&all[i], s) {
			v = max(v, s.Place.Tag)
		}
	}
	return v
}

// NeedsPlace reports whether waiting bead b, with state s, needs a place in
// the queue: it has none, or it has one for another priority. A bead whose
// priority changes takes a new place for its new priority.
func NeedsPlace(b *beadtype.Bead, s State) bool {
	return InQueue(b) && (s.Place == nil || s.Place.Priority != b.Priority)
}

// NewPlace is b's place in the queue, among all, with the queue's clock
// (QueueClock(all)): one step past the later of the clock and the last tag
// waiting at b's priority.
func NewPlace(all []beadtype.Bead, clock int64, b *beadtype.Bead) runrec.Place {
	last := clock
	for i := range all {
		x := &all[i]
		if x.ID == b.ID || x.Priority != b.Priority || !InQueue(x) {
			continue
		}
		if s, _, err := LoadState(x); err == nil && s.Place != nil && s.Place.Priority == x.Priority {
			last = max(last, s.Place.Tag)
		}
	}
	return runrec.Place{Tag: last + QueueStep(b.Priority), Priority: b.Priority}
}
