package pipeline

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Every bead joins the queue through refinement: a bead is shaped once
// refinement made it ready (Refined), and a shaped bead that names no risk
// joins the queue by itself, in its place's order, while the queue has
// room. One that names a risk waits for the lead's yes (Select). The queue
// holds at most one bead that could start per run slot, so a spec is never
// written long before it is built.

// Shaped reports whether refinement made b ready and nothing has queued it:
// ready, with no stage, open, and neither set aside nor waiting on anyone.
func Shaped(b *beadtype.Bead) bool {
	return b.Status == beadtype.StatusOpen && b.Type != "epic" && b.Stage() == "" && b.Assignee == "" &&
		b.Has(beadtype.Ready) && b.Has(Refined) &&
		!b.Has(beadtype.SetAside) && !b.Has(beadtype.NeedsHuman) && !b.Has(beadtype.DropRequested) && !b.Has(beadtype.Replan)
}

// Queueable reports whether shaped bead b, with state s, joins the queue
// without the lead: it names no risk, adopts no branch (adopting one asks
// GitHub, which the lead's select does), and has its place for its priority.
func Queueable(b *beadtype.Bead, s State) bool {
	return Shaped(b) && len(beadtype.RiskNames(b.Labels)) == 0 && b.Adopts() == "" &&
		s.Place != nil && s.Place.Priority == b.Priority
}

// queued reports whether b is in the queue and could start: given
// stage:implement, not taken, not waiting on anyone, and not waiting on an
// open bead (open lists the beads not closed).
func queued(b *beadtype.Bead, open map[string]bool) bool {
	return b.Status == beadtype.StatusOpen && b.Stage() == beadtype.StageImplement && b.Assignee == "" &&
		!b.Has(beadtype.NeedsHuman) && !b.Has(beadtype.DropRequested) && !waitsOnOpen(b, open)
}

// waitsOnOpen reports whether b waits on a bead in open (a blocks link).
func waitsOnOpen(b *beadtype.Bead, open map[string]bool) bool {
	return slices.ContainsFunc(b.Dependencies, func(d beadtype.Dep) bool {
		return d.Type == "blocks" && d.DependsOn != b.Parent && d.DependsOn != b.ID && open[d.DependsOn]
	})
}

// notClosed are the ids of the beads of all that are not closed.
func notClosed(all []beadtype.Bead) map[string]bool {
	open := map[string]bool{}
	for _, b := range all {
		if b.Status != beadtype.StatusClosed {
			open[b.ID] = true
		}
	}
	return open
}

// QueueRoom is how many beads refinement may make ready now: the repo's run
// slots, less the beads in the queue that could start and the shaped beads
// waiting to join it or for the lead's yes. A bead that waits on another
// does not count. A shaped bead joining the queue leaves it as it was; a
// start frees one.
func QueueRoom(all []beadtype.Bead, slots int) int {
	open, n := notClosed(all), 0
	for i := range all {
		b := &all[i]
		if (queued(b, open) || Shaped(b)) && !waitsOnOpen(b, open) {
			n++
		}
	}
	return max(0, slots-n)
}

// AutoQueue picks the beads of all that join the queue now (Queueable, and
// not waiting on an open bead), lowest place first, as many as the queue
// has room for: slots less the beads in it that could start.
func AutoQueue(all []beadtype.Bead, slots int) []string {
	open, in := notClosed(all), 0
	type cand struct {
		id  string
		tag int64
	}
	var cands []cand
	for i := range all {
		b := &all[i]
		if queued(b, open) {
			in++
			continue
		}
		s, _, err := LoadState(b)
		if err == nil && Queueable(b, s) && !waitsOnOpen(b, open) {
			cands = append(cands, cand{b.ID, s.Place.Tag})
		}
	}
	slices.SortFunc(cands, func(a, b cand) int { return cmp.Or(cmp.Compare(a.tag, b.tag), strings.Compare(a.id, b.id)) })
	var out []string
	for _, c := range cands[:min(len(cands), max(0, slots-in))] {
		out = append(out, c.id)
	}
	return out
}
