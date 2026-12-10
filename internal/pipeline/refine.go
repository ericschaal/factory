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

// Refined labels a bead that refinement made ready: shaped (Shaped). Only a
// shaped bead joins the queue without the lead.
const Refined = "refined"

// RefineSent labels a bead refinement sent to the planner. While it is the
// planner's or the lead's turn on it, it counts against PlanSlots.
const RefineSent = "refine-sent"

// ActorRefine files refinement's own ideas, so a later round may close them.
const ActorRefine = "factory-refine"

// RefineRetry is the minimum time from the start of a round that applied
// nothing to the start of an automatic retry.
const RefineRetry = time.Hour

// Backlog picks the beads refinement may touch from every open and deferred
// bead, and says which the factory filed itself (own): a follow-up (it
// carries a discovered-from dep), an earlier round's idea, a retro finding
// or an audit proposal. Only an own bead may be closed, and only while no
// open bead depends on it or is under it. A bead the planner made ready that
// refinement has not shaped yet is in; shaped, queued and in-flight work,
// beads a planning conversation holds until the lead answers, epics and
// beads waiting on the lead are left out.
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
		own := b.CreatedBy == ActorRefine || b.CreatedBy == ActorRetro || b.CreatedBy == ActorAudit || slices.ContainsFunc(b.Dependencies, func(d beadtype.Dep) bool { return d.Type == "discovered-from" })
		out = append(out, contract.BacklogBead{ID: b.ID, Title: b.Title, Type: b.Type, Status: b.Status, Priority: b.Priority,
			Labels: b.Labels, Description: b.Description, Design: b.Design, Criteria: b.AcceptanceCriteria,
			Own: own, Closable: own && b.DependentCount == 0 && !parents[b.ID], Hash: Hash(&b)})
	}
	return out
}

// InFlight lists the beads Backlog leaves out because they are queued or in
// flight: shaped, in a stage, or held by a run.
// Refinement may touch none of them, but sees them so it can tell a backlog
// bead that repeats one.
func InFlight(all []beadtype.Bead) []contract.InFlightBead {
	var out []contract.InFlightBead
	for _, b := range all {
		if b.Status == beadtype.StatusClosed || b.Type == "epic" || (!b.Has(beadtype.Ready) || !b.Has(Refined)) && b.Stage() == "" && b.Assignee == "" {
			continue
		}
		out = append(out, contract.InFlightBead{ID: b.ID, Title: b.Title, Severity: Severity(&b), Goal: GoalOf(&b)})
	}
	return out
}

// KnownBroken lists the open beads other than self rated broken or blocker,
// worst first, as InFlight lists them: what an implement run checks a
// failure against before taking it for its own.
func KnownBroken(all []beadtype.Bead, self string) []contract.InFlightBead {
	var out []contract.InFlightBead
	for _, b := range all {
		sev := Severity(&b)
		if b.ID == self || b.Status == beadtype.StatusClosed || b.Type == "epic" || sev != "broken" && sev != "blocker" {
			continue
		}
		out = append(out, contract.InFlightBead{ID: b.ID, Title: b.Title, Severity: sev, Goal: GoalOf(&b)})
	}
	slices.SortStableFunc(out, func(a, b contract.InFlightBead) int {
		return slices.Index(Severities, a.Severity) - slices.Index(Severities, b.Severity)
	})
	return out
}

// touchable says whether refinement may act on b: what Sendable allows, or
// a bead the planner made ready that refinement has not shaped, and never a
// bead whose state it cannot read.
func touchable(b *beadtype.Bead) bool {
	s, _, err := LoadState(b)
	if err != nil || b.Status != beadtype.StatusOpen && b.Status != beadtype.StatusDeferred {
		return false
	}
	return Sendable(b, s) || Owner(b, s) == OwnerReady && !b.Has(Refined) && !b.Has(beadtype.SetAside) && !b.Has(beadtype.NeedsHuman)
}

// Hash is a bead's content: what a move rewrites or decides on. A move is
// applied only while the bead still has the hash the brief showed.
func Hash(b *beadtype.Bead) string {
	labels := slices.Clone(b.Labels)
	slices.Sort(labels)
	prio := b.Priority
	if Computed(b) {
		prio = -1 // code writes it from what the hash covers and the brief: not a change of the bead
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%s\x00%s", b.Title, b.Description, b.Design, b.AcceptanceCriteria,
		b.Status, prio, b.Assignee, strings.Join(labels, ","))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Fingerprint is what refinement acts on, as a whole: the backlog's content,
// how many beads it may make ready, and the product brief (brief, as
// stored). A round starts only when it differs
// from the one the last round ended with, so the factory's own writes to
// queued and in-flight beads never start one, but a queued bead starting
// does: the queue has room again.
func Fingerprint(all []beadtype.Bead, slots int, brief string) string {
	backlog := Backlog(all)
	keys := make([]string, 0, len(backlog)+1)
	for _, b := range backlog {
		keys = append(keys, b.ID+"="+b.Hash)
	}
	slices.Sort(keys)
	keys = append(keys, fmt.Sprintf("queue-room=%d", QueueRoom(all, slots)), fmt.Sprintf("plan-slots=%d", PlanSlots(all, slots)), "brief="+brief)
	h := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(h[:])[:16]
}

// PlanSlots is how many beads refinement may send to the planner now, of
// the repo's run slots: one while other work is queued or in flight, every
// slot when none is. Its earlier sends count against that until the lead
// queues, sets aside or drops them: while the planner has one, while it asks
// the lead, and while it is ready and waits for the lead's Queue it. So a
// planner result never starts another send by itself.
func PlanSlots(all []beadtype.Bead, slots int) int {
	sent, other := 0, false
	for _, b := range all {
		if b.Status == beadtype.StatusClosed {
			continue
		}
		if b.Stage() != "" || Shaped(&b) {
			other = true
		}
		if b.Has(RefineSent) && !b.Has(beadtype.SetAside) {
			if s, _, err := LoadState(&b); err != nil || Owner(&b, s) != OwnerNone && Owner(&b, s) != OwnerLater {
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

// Outdated is the fingerprint a round ends with when it skipped a move
// because the bead changed since its brief: it matches no backlog, so the
// next round sees that change.
const Outdated = "outdated"

// RequestedMeanwhile reports whether the backlog after a round holds a bead
// the lead asked to queue (QueueRequest), not shaped (Refined), whose request
// the round's brief (before) did not show: the request is new, or the bead
// is not as the brief showed it and the round did not write it (wrote). The
// round never saw that request, so it is outdated.
func RequestedMeanwhile(before, after []beadtype.Bead, wrote map[string]bool) bool {
	seen := map[string]*beadtype.Bead{}
	for i := range before {
		seen[before[i].ID] = &before[i]
	}
	for i := range after {
		b := &after[i]
		if !b.Has(QueueRequest) || b.Has(Refined) {
			continue
		}
		was := seen[b.ID]
		if was == nil || !was.Has(QueueRequest) || !wrote[b.ID] && Hash(was) != Hash(b) {
			return true
		}
	}
	return false
}

// ReshapedMeanwhile reports whether the backlog after a round holds a bead
// that was shaped in the round's brief (before), so the round was not given
// it, and that refinement may act on now though the round did not write it
// (wrote): a groom sent it back to Shaping while the round ran, so the round
// is outdated.
func ReshapedMeanwhile(before, after []beadtype.Bead, wrote map[string]bool) bool {
	shaped := map[string]bool{}
	for i := range before {
		if Shaped(&before[i]) {
			shaped[before[i].ID] = true
		}
	}
	for i := range after {
		if b := &after[i]; shaped[b.ID] && !wrote[b.ID] && touchable(b) {
			return true
		}
	}
	return false
}

// EndFingerprint is the fingerprint a round ends with, given whether it
// applied its result, whether it skipped a move on a bead changed since its
// brief, and the backlog's fingerprint now (now), so that its own writes
// start no other round.
func EndFingerprint(applied, outdated bool, now string) string {
	switch {
	case !applied:
		return NotApplied
	case outdated:
		return Outdated
	}
	return now
}

// LastRefine is the last refinement round, as the event log shows it.
type LastRefine struct {
	Run         string
	Started     time.Time
	Ended       time.Time
	Fingerprint string   // the backlog when it ended
	Turn        SlotTurn // who took the last slot a due round and a new build both wanted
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
	Fetched     bool // this tick's git fetch worked
	Paused      bool // paused or at a usage limit
	FreeSlot    bool // a run slot is free before this tick's starts (TakeTurns shares it)
	Room        int  // how many beads the round may make ready (QueueRoom)
	Forced      bool // `factory refine` asked for a round
	Fingerprint string
	Last        LastRefine
	Now         time.Time
	Timeout     time.Duration
}

// Possible is RefineDue before the backlog is read: false means no round
// starts whatever the backlog holds, so the dispatcher need not read it.
func (r RefineNow) Possible() bool {
	return r.Fetched && !r.Paused && r.FreeSlot && !r.Last.Live(r.Now, r.Timeout)
}

// RefineDue reports whether a refinement round should start now.
// Automatic rounds need room in the queue. A round that applied nothing
// backs off so a usage limit or a bad answer cannot trigger a run every tick.
func RefineDue(r RefineNow) bool {
	switch {
	case !r.Possible():
		return false
	case r.Forced:
		return true
	case r.Last.Failed() && r.Now.Sub(r.Last.Started) < RefineRetry:
		return false
	}
	return r.Room > 0 && r.Fingerprint != r.Last.Fingerprint
}
