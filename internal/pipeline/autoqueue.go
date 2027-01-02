package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Every bead joins the queue through refinement: a bead is shaped once
// refinement made it ready (Refined), and a shaped bead that names no risk
// joins the queue by itself, in fair-share order (Turns), while the queue
// has room. One that names a risk its goal does not cover (beadtype.Unapproved)
// waits for the lead's yes (Approve). The queue
// holds at most one bead that could start per run slot, so a spec is never
// written long before it is built.

// QueueRequest labels a bead the lead said Queue it to before refinement
// shaped it: once shaped with no risk left to approve, it joins the queue
// at once (Requested), past its turn, like any Queue it.
const QueueRequest = "queue-request"

// RequestCleared ends the event detail of a refinement move that took the
// lead's queue request off its bead.
const RequestCleared = " (the queue request was cleared)"

// SetAsideRemoves are the labels setting Backlog bead b aside takes off: it
// leaves the planner and refinement, and the lead's request on it ends. A
// requested bead refinement shaped with a risk the lead has not approved
// loses its shape too, so a later Queue it asks refinement again rather
// than allowing that risk unseen; so does one not shaped when read, which
// refinement may shape before the write.
func SetAsideRemoves(b *beadtype.Bead) []string {
	out := []string{beadtype.Replan, RefineSent, QueueRequest}
	if b.Has(QueueRequest) && (!b.Has(Refined) || len(beadtype.Unapproved(b.Labels)) > 0) {
		out = append(out, Refined)
	}
	return out
}

// Requested picks the beads of all that the lead asked to queue
// (QueueRequest) and that may now join the queue by themselves
// (Queueable): they join now, with no turn taken and whatever the room.
func Requested(all []beadtype.Bead) []string {
	var out []string
	for i := range all {
		if b := &all[i]; b.Has(QueueRequest) && Queueable(b) {
			out = append(out, b.ID)
		}
	}
	return out
}

// Shaped reports whether refinement made b ready and nothing has queued it:
// ready, with no stage, open, and neither set aside nor waiting on anyone.
func Shaped(b *beadtype.Bead) bool {
	return waitsInBacklog(b) && b.Has(Refined)
}

// Unrefined reports whether b is ready in the Backlog, as Shaped, but
// refinement has not checked it yet.
func Unrefined(b *beadtype.Bead) bool {
	return waitsInBacklog(b) && !b.Has(Refined)
}

// ReadyInBacklog reports whether b is ready in the Backlog and refinement or
// the queue can still take it: open, or deferred and unrefined. Once refined,
// a deferred bead is past refinement and cannot join the queue.
func ReadyInBacklog(b *beadtype.Bead) bool {
	return (b.Status == beadtype.StatusOpen || b.Status == beadtype.StatusDeferred && !b.Has(Refined)) && readyUnheld(b)
}

// waitsInBacklog reports whether b is ready in the Backlog and open, so it
// can join the queue.
func waitsInBacklog(b *beadtype.Bead) bool {
	return b.Status == beadtype.StatusOpen && readyUnheld(b)
}

// readyUnheld reports whether b, whatever its status, is ready and nothing
// has queued it: with no stage, and neither set aside nor waiting on anyone.
func readyUnheld(b *beadtype.Bead) bool {
	return b.Type != "epic" && b.Stage() == "" && b.Assignee == "" &&
		b.Has(beadtype.Ready) && !b.Has(PlanEditPending) &&
		!b.Has(beadtype.SetAside) && !b.Has(beadtype.NeedsHuman) && !b.Has(beadtype.DropRequested) && !b.Has(beadtype.Replan)
}

// Queueable reports whether shaped bead b joins the queue on its turn: the
// lead approved every risk it names (Approve), and it adopts no branch
// (adopting one asks GitHub, which the lead's Queue it does).
func Queueable(b *beadtype.Bead) bool {
	return Shaped(b) && len(beadtype.Unapproved(b.Labels)) == 0 && b.Adopts() == ""
}

// queued reports whether b is in the queue and could start: given
// stage:implement, not taken, not waiting on anyone, and not waiting on an
// open bead (open lists the beads not closed).
func queued(b *beadtype.Bead, open map[string]bool) bool {
	return b.Status == beadtype.StatusOpen && b.Stage() == beadtype.StageImplement && b.Assignee == "" && !b.Has(PlanEditPending) &&
		!b.Has(beadtype.NeedsHuman) && !b.Has(beadtype.DropRequested) && !waitsOnOpen(b, open)
}

func isPrerequisite(b *beadtype.Bead, d beadtype.Dep) bool {
	return d.Type == "blocks" && d.DependsOn != b.Parent && d.DependsOn != b.ID
}

// Prerequisites returns the ids that must close before b can start.
func Prerequisites(b *beadtype.Bead) []string {
	var ids []string
	for _, d := range b.Dependencies {
		if isPrerequisite(b, d) {
			ids = append(ids, d.DependsOn)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func waitingOn(b *beadtype.Bead, open map[string]bool) []string {
	return slices.DeleteFunc(Prerequisites(b), func(id string) bool { return !open[id] })
}

func waitsOnOpen(b *beadtype.Bead, open map[string]bool) bool {
	return slices.ContainsFunc(b.Dependencies, func(d beadtype.Dep) bool {
		return isPrerequisite(b, d) && open[d.DependsOn]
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

// QueuePolicy sets the room for automatic admission and refinement.
type QueuePolicy struct {
	Slots          int
	PathScheduling bool
}

func (q QueuePolicy) holders(all []beadtype.Bead) map[string]string {
	if !q.PathScheduling {
		return nil
	}
	return WorkHolders(all)
}

func heldForAdmission(b *beadtype.Bead, holders map[string]string) bool {
	return len(holders) > 0 && workWait(b, holders, true).Holder != ""
}

// QueueRoom is how many beads refinement may make ready now: the repo's run
// slots, less the beads in the queue that could start and the shaped beads
// with no risk left for the lead to approve. A bead that waits on another
// does not count. A shaped bead joining the queue leaves it as it was; a
// start frees one.
func QueueRoom(all []beadtype.Bead, q QueuePolicy) int {
	open, n := notClosed(all), 0
	holders := q.holders(all)
	for i := range all {
		b := &all[i]
		ready := Shaped(b) && len(beadtype.Unapproved(b.Labels)) == 0 && !waitsOnOpen(b, open)
		if (queued(b, open) || ready) && !heldForAdmission(b, holders) {
			n++
		}
	}
	return max(0, q.Slots-n)
}

// ApprovalRoom is how many more beads refinement may shape to wait for the
// lead's approval of their risks. A blocked bead cannot take the slot its
// prerequisite needs.
func ApprovalRoom(all []beadtype.Bead, slots int) int {
	open, n := notClosed(all), 0
	for i := range all {
		b := &all[i]
		if Shaped(b) && len(beadtype.Unapproved(b.Labels)) > 0 && !waitsOnOpen(b, open) {
			n++
		}
	}
	return max(0, slots-n)
}
