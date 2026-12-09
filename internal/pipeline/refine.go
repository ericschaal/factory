package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// Refined labels a bead that refinement made ready. While one is in flight,
// refinement makes no other bead ready.
const Refined = "refined"

// RefineSent labels a bead refinement sent to the planner. While it is the
// planner's or the lead's turn on it, it counts against PlanSlots.
const RefineSent = "refine-sent"

// ActorRefine files refinement's own ideas, so a later round may close them.
const ActorRefine = "factory-refine"

// RefineEvery is the least time between two refinement rounds a backlog
// change starts.
const RefineEvery = time.Hour

// Backlog picks the beads refinement may touch from every open and deferred
// bead, and says which the factory filed itself (own): a follow-up (it
// carries a discovered-from dep) or an earlier round's idea. Only an own
// bead may be made ready, and closed while no open bead depends on it or is
// under it. Queued and in-flight work, beads a planning
// conversation holds until the lead answers, epics and beads waiting on the
// lead are left out.
func Backlog(all []beadtype.Bead) []contract.BacklogBead {
	parents := map[string]bool{}
	for _, b := range all {
		if b.Parent != "" {
			parents[b.Parent] = true
		}
	}
	var out []contract.BacklogBead
	for _, b := range all {
		if !touchable(&b) {
			continue
		}
		own := b.CreatedBy == ActorRefine || slices.ContainsFunc(b.Dependencies, func(d beadtype.Dep) bool { return d.Type == "discovered-from" })
		out = append(out, contract.BacklogBead{ID: b.ID, Title: b.Title, Type: b.Type, Status: b.Status, Priority: b.Priority,
			Labels: b.Labels, Description: b.Description, Design: b.Design, Criteria: b.AcceptanceCriteria,
			Own: own, Closable: own && b.DependentCount == 0 && !parents[b.ID], Hash: Hash(&b)})
	}
	return out
}

// InFlight lists the beads Backlog leaves out because they are queued or in
// flight: ready for the lead's select, in a stage, or held by a run.
// Refinement may touch none of them, but sees them so it can tell a backlog
// bead that repeats one.
func InFlight(all []beadtype.Bead) []contract.InFlightBead {
	var out []contract.InFlightBead
	for _, b := range all {
		if b.Status == beadtype.StatusClosed || b.Type == "epic" || !b.Has(beadtype.Ready) && b.Stage() == "" && b.Assignee == "" {
			continue
		}
		out = append(out, contract.InFlightBead{ID: b.ID, Title: b.Title})
	}
	return out
}

// touchable says whether refinement may act on b: what Sendable allows,
// and never a bead whose state it cannot read.
func touchable(b *beadtype.Bead) bool {
	s, _, err := LoadState(b)
	return err == nil && (b.Status == beadtype.StatusOpen || b.Status == beadtype.StatusDeferred) && Sendable(b, s)
}

// Hash is a bead's content: what a move rewrites or decides on. A move is
// applied only while the bead still has the hash the brief showed.
func Hash(b *beadtype.Bead) string {
	labels := slices.Clone(b.Labels)
	slices.Sort(labels)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%s\x00%s", b.Title, b.Description, b.Design, b.AcceptanceCriteria,
		b.Status, b.Priority, b.Assignee, strings.Join(labels, ","))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Fingerprint is what refinement acts on, as a whole: the backlog's content
// and how many beads it may make ready. A round starts only when it differs
// from the one the last round ended with, so the factory's own writes to
// queued and in-flight beads never start one, but a refined bead finishing,
// or the lead's work finishing, does: more may then be made ready.
func Fingerprint(all []beadtype.Bead, slots int) string {
	backlog := Backlog(all)
	keys := make([]string, 0, len(backlog)+1)
	for _, b := range backlog {
		keys = append(keys, b.ID+"="+b.Hash)
	}
	slices.Sort(keys)
	keys = append(keys, fmt.Sprintf("ready-slots=%d", ReadySlots(all, slots)), fmt.Sprintf("plan-slots=%d", PlanSlots(all, slots)))
	h := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(h[:])[:16]
}

// ReadySlots is how many beads refinement may make ready now, of the repo's
// run slots. While other work (the lead's, the planner's) is queued or in
// flight, refinement keeps one bead going; with none, it may fill every
// slot. Its beads still in the pipeline count against that, waiting on the
// lead included: they still need someone's attention.
func ReadySlots(all []beadtype.Bead, slots int) int {
	refined, other := 0, false
	for _, b := range all {
		switch {
		case b.Status == beadtype.StatusClosed || b.Stage() == "":
		case b.Has(Refined):
			refined++
		default:
			other = true
		}
	}
	limit := slots
	if other || limit < 1 {
		limit = 1
	}
	return max(0, limit-refined)
}

// PlanSlots is how many beads refinement may send to the planner now, of
// the repo's run slots: one while other work is queued or in flight, every
// slot when none is. Its earlier sends count against that until the lead
// selects, parks or drops them: while the planner has one, while it asks
// the lead, and while it is ready and waits for the lead's select. So a
// planner result never starts another send by itself.
func PlanSlots(all []beadtype.Bead, slots int) int {
	sent, other := 0, false
	for _, b := range all {
		if b.Status == beadtype.StatusClosed {
			continue
		}
		if b.Stage() != "" {
			other = true
		}
		if b.Has(RefineSent) && !b.Has(beadtype.SetAside) {
			if s, _, err := LoadState(&b); err != nil || Owner(&b, s) != OwnerNone && Owner(&b, s) != OwnerParked {
				sent++
			}
		}
	}
	limit := slots
	if other || limit < 1 {
		limit = 1
	}
	return max(0, limit-sent)
}

// NotApplied is the fingerprint a round that applied nothing (a failure, a
// limit, a stop) ends with: it matches no backlog.
const NotApplied = "not applied"

// LastRefine is the last refinement round, as the event log shows it.
type LastRefine struct {
	Run         string
	Started     time.Time
	Ended       time.Time
	Fingerprint string // the backlog when it ended
}

// Live reports whether the round is still going: started, not ended, and
// younger than timeout. An older one was lost to a restart.
func (l LastRefine) Live(now time.Time, timeout time.Duration) bool {
	return l.Started.After(l.Ended) && now.Sub(l.Started) < timeout
}

// Failed reports whether the last round ended having applied nothing.
func (l LastRefine) Failed() bool { return !l.Ended.IsZero() && l.Fingerprint == NotApplied }

// Lost reports whether the last round started and never ended in time.
func (l LastRefine) Lost(now time.Time, timeout time.Duration) bool {
	return l.Started.After(l.Ended) && now.Sub(l.Started) >= timeout
}

// RefineNow is what decides whether a refinement round starts.
type RefineNow struct {
	Charter     bool // .factory/charter.md exists
	Fetched     bool // this tick's git fetch worked
	Paused      bool // paused or at a usage limit
	FreeSlot    bool // a run slot is free after this tick's starts
	ReadySlots  int  // how many beads the round may make ready
	Forced      bool // `factory refine` asked for a round
	Fingerprint string
	Last        LastRefine
	Now         time.Time
	Timeout     time.Duration
}

// Possible is RefineDue before the backlog is read: false means no round
// starts whatever the backlog holds, so the dispatcher need not read it.
func (r RefineNow) Possible() bool {
	return r.Charter && r.Fetched && !r.Paused && r.FreeSlot && !r.Last.Live(r.Now, r.Timeout)
}

// RefineDue says whether a round starts now. Without a charter, on a tick
// whose fetch failed (origin would be stale), paused or with no free slot,
// never; with one already going, never. Asked for by the
// lead, yes. Otherwise only when the backlog changed since the last round
// ended: right away when the round may make work ready, so free slots are
// filled, else at most once every RefineEvery. After a round that applied
// nothing, the next waits RefineEvery whatever changed, so a usage limit or
// a bad answer cannot start a round every tick.
func RefineDue(r RefineNow) bool {
	switch {
	case !r.Possible():
		return false
	case r.Forced:
		return true
	case r.Last.Failed():
		return r.Now.Sub(r.Last.Started) >= RefineEvery
	}
	return r.Fingerprint != r.Last.Fingerprint && (r.ReadySlots > 0 || r.Now.Sub(r.Last.Started) >= RefineEvery)
}
