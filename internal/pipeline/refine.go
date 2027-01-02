package pipeline

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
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

// RefineRetry is the minimum time from the start of the n-th round in a row
// that applied nothing (failed or lost) to the start of an automatic retry:
// it doubles with each, so a round that fails every time runs ever more
// rarely.
func RefineRetry(n int) time.Duration {
	const first, most = 10 * time.Minute, 6 * time.Hour
	d := first
	for i := 1; i < n && d < most; i++ {
		d *= 2
	}
	return min(d, most)
}

// Backlog picks the beads refinement may touch from every open and deferred
// bead, and says which the factory filed itself (own): a follow-up (it
// carries a discovered-from dep), an earlier round's idea, a retro finding
// or an audit proposal. Only an own bead may be closed, and only while no
// open bead depends on it or is under it. A bead the planner made ready that
// refinement has not shaped yet is in; shaped, queued and in-flight work,
// beads a planning conversation holds until the lead answers, epics and
// beads waiting on the lead or an open prerequisite are left out.
func Backlog(all []beadtype.Bead) []contract.BacklogBead {
	open := notClosed(all)
	parents := map[string]bool{}
	for _, b := range all {
		if b.Parent != "" {
			parents[b.Parent] = true
		}
	}
	var out []contract.BacklogBead
	for _, b := range all {
		if !touchable(&b) || waitsOnOpen(&b, open) {
			continue
		}
		own := false
		switch SourceOf(&b) {
		case beadtype.Refine, beadtype.FollowUp, beadtype.Retro, beadtype.Audit:
			own = true
		}
		out = append(out, contract.BacklogBead{ID: b.ID, Title: b.Title, Type: b.Type, Status: b.Status, Priority: b.Priority,
			Labels: b.Labels, Description: b.Description, Design: b.Design, Criteria: b.AcceptanceCriteria,
			Own: own, Closable: own && b.DependentCount == 0 && !parents[b.ID], Hash: Hash(&b)})
	}
	return out
}

// InFlight keeps waiting and active beads visible for deduplication and rating.
// A dependent waiting to start must not look like work already underway.
func InFlight(all []beadtype.Bead) []contract.InFlightBead {
	open := notClosed(all)
	var out []contract.InFlightBead
	for _, b := range all {
		if b.Status == beadtype.StatusClosed || b.Type == "epic" || b.Has(PlanEditPending) {
			continue
		}
		stage := b.Stage()
		var waits []string
		beforeStart := b.Assignee == "" && b.Status != beadtype.StatusInProgress
		if beforeStart && (stage == "" || stage == beadtype.StageImplement) {
			waits = waitingOn(&b, open)
		}
		shaped := b.Has(beadtype.Ready) && b.Has(Refined)
		active := b.Assignee != "" || stage != "" || shaped
		if !active && (len(waits) == 0 || !touchable(&b)) {
			continue
		}
		out = append(out, contract.InFlightBead{
			ID: b.ID, Title: b.Title, Urgent: Urgency(&b), Goal: GoalOf(&b), WaitsOn: waits,
		})
	}
	return out
}

// RefinementBlocked rechecks a move against the current prerequisite beads.
// As at the start of the round, the drop step owns those being dropped.
func RefinementBlocked(prerequisites []beadtype.Bead) bool {
	return slices.ContainsFunc(prerequisites, func(b beadtype.Bead) bool {
		return b.Status != beadtype.StatusClosed && !b.Has(beadtype.DropRequested)
	})
}

// KnownBroken lists the open beads other than self rated urgent, as
// InFlight lists them: what an implement run checks a failure against
// before taking it for its own.
func KnownBroken(all []beadtype.Bead, self string) []contract.InFlightBead {
	var out []contract.InFlightBead
	for _, b := range all {
		if b.ID == self || b.Status == beadtype.StatusClosed || b.Type == "epic" || !Urgent(&b) {
			continue
		}
		out = append(out, contract.InFlightBead{ID: b.ID, Title: b.Title, Urgent: Urgency(&b), Goal: GoalOf(&b)})
	}
	return out
}

// touchable says whether refinement may act on b: what Sendable allows, or
// a bead the planner made ready that refinement has not shaped, and never a
// bead whose state it cannot read or whose replan failed, which is the
// lead's to send again.
func touchable(b *beadtype.Bead) bool {
	s, _, err := LoadState(b)
	if err != nil || s.ReplanFailed != "" || b.Status != beadtype.StatusOpen && b.Status != beadtype.StatusDeferred {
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
// stored). A round starts when it differs from the one the last round ended
// with, so the factory's own writes to queued and in-flight beads never
// start one, but a queued bead starting does: the queue has room again.
func Fingerprint(all []beadtype.Bead, q QueuePolicy, brief string) string {
	backlog := Backlog(all)
	keys := make([]string, 0, len(backlog)+4)
	for _, b := range backlog {
		keys = append(keys, b.ID+"="+b.Hash)
	}
	for _, b := range InFlight(all) {
		if len(b.WaitsOn) != 0 {
			keys = append(keys, b.ID+" waits on "+strings.Join(b.WaitsOn, ","))
		}
	}
	slices.Sort(keys)
	keys = append(keys,
		fmt.Sprintf("queue-room=%d", QueueRoom(all, q)),
		fmt.Sprintf("approval-room=%d", ApprovalRoom(all, q.Slots)),
		fmt.Sprintf("plan-slots=%d", PlanSlots(all, q.Slots)),
		"brief="+brief,
	)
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

// LostRound is the fingerprint the dispatcher ends a lost round with: it
// matches no backlog.
const LostRound = "lost"

// Outdated is the fingerprint a round ends with when it skipped a move
// because the bead changed since its brief: it matches no backlog, so the
// next round sees that change.
const Outdated = "outdated"

// RoundWrite is one of a round's writes to bead ID, with the values it
// wrote: the planning text (Text's Title, Description, Design and
// Acceptance; nil keeps it), the status ("" keeps it), and the labels it
// added and removed. Filed marks a bead the round filed from Text, its idea.
type RoundWrite struct {
	ID          string
	Text        *beadtype.Spec
	WritePaths  []string
	Status      string
	Add, Remove []string
	Filed       bool
}

// RoundFingerprint is the fingerprint of the backlog a round was briefed on
// (before) plus its own writes, replayed on it with the values they wrote.
// Whatever someone else filed or changed while it ran, even on a bead the
// round wrote, stays out or as before, so the next round sees it. The room
// and plan slots its own moves took are included so they start no other round.
func RoundFingerprint(before []beadtype.Bead, writes []RoundWrite, q QueuePolicy, brief string) string {
	own := slices.Clone(before)
	at := map[string]int{}
	for i, b := range own {
		at[b.ID] = i
	}
	for _, w := range writes {
		if w.Filed {
			if t := w.Text; t != nil {
				status := cmp.Or(t.Status, beadtype.StatusOpen)
				own = append(own, beadtype.Bead{ID: w.ID, Title: t.Title, Type: t.Type, Description: t.Description, Design: t.Design,
					AcceptanceCriteria: t.Acceptance, Status: status, Priority: t.Priority, Labels: t.FiledLabels(), CreatedBy: ActorRefine})
			}
			continue
		}
		i, ok := at[w.ID]
		if !ok {
			continue
		}
		b := &own[i]
		if t := w.Text; t != nil {
			b.Title, b.Description, b.Design, b.AcceptanceCriteria = t.Title, t.Description, t.Design, t.Acceptance
			if q.PathScheduling {
				replayWritePaths(b, w.WritePaths)
			}
		}
		b.Status = cmp.Or(w.Status, b.Status)
		labels := slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return slices.Contains(w.Remove, l) })
		for _, l := range w.Add {
			if !slices.Contains(labels, l) {
				labels = append(labels, l)
			}
		}
		b.Labels = labels
	}
	return Fingerprint(own, q, brief)
}

func replayWritePaths(b *beadtype.Bead, paths []string) {
	s, _, err := LoadState(b)
	if err != nil {
		return
	}
	s.V, s.WritePaths = StateVersion, paths
	raw, err := json.Marshal(s)
	if err != nil {
		return
	}
	b.Metadata = maps.Clone(b.Metadata)
	if b.Metadata == nil {
		b.Metadata = map[string]json.RawMessage{}
	}
	b.Metadata[beadtype.MetaKey] = raw
}

// EndFingerprint is the fingerprint a round ends with, given whether it
// applied its result, whether it skipped a move on a bead changed since its
// brief, and the fingerprint of its brief's backlog plus its own writes
// (RoundFingerprint).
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
	Fails       int      // rounds in a row, to the last ended, that applied nothing: failed or lost
	Turn        SlotTurn // who took the last slot a due round and a new build both wanted
}

// Live reports whether the round is still going: started, not ended, and
// younger than timeout. An older one was lost to a restart.
func (l LastRefine) Live(now time.Time, timeout time.Duration) bool {
	return l.Started.After(l.Ended) && now.Sub(l.Started) < timeout
}

// Lost reports whether the last round started and never ended in time.
func (l LastRefine) Lost(now time.Time, timeout time.Duration) bool {
	return l.Started.After(l.Ended) && now.Sub(l.Started) >= timeout
}

// RefineNow is what decides whether a refinement round starts.
type RefineNow struct {
	Fetched     bool // this tick's git fetch worked
	Paused      bool // paused or at a usage limit
	FreeSlot    bool // a run slot is free before this tick's starts (TakeTurns shares it)
	Planning    bool // a planning round (refinement, replan, audit) holds the repo
	Forced      bool // `factory refine` asked for a round
	Fingerprint string
	Last        LastRefine
	Now         time.Time
	Timeout     time.Duration
}

// Possible is RefineDue before the backlog is read: false means no round
// starts whatever the backlog holds, so the dispatcher need not read it.
func (r RefineNow) Possible() bool {
	return r.Fetched && !r.Paused && r.FreeSlot && !r.Planning && !r.Last.Live(r.Now, r.Timeout)
}

// RefineDue reports whether a refinement round should start now: when the
// backlog changed since the last round, whatever the queue's room, since a
// round with none still closes, rates and updates. Rounds that applied nothing
// back off (RefineRetry), so a usage limit or a bad answer cannot trigger a
// run every tick.
func RefineDue(r RefineNow) bool {
	switch {
	case !r.Possible():
		return false
	case r.Forced:
		return true
	case r.Last.Fails > 0 && r.Now.Sub(r.Last.Started) < RefineRetry(r.Last.Fails):
		return false
	}
	return r.Fingerprint != r.Last.Fingerprint
}

// RefineWrite is what a refinement move writes on a bead: the planning text
// (nil keeps it), and the status, label changes and state after it.
type RefineWrite struct {
	Text *beadtype.Spec
	LifecycleUpdate
}

// RefineMove is refinement move m on bead cur, with state s. The move table
// decides its status and lifecycle labels (Apply) and refuses a move the
// bead's state does not allow; closable is whether refinement may close cur.
// An update, which leaves the bead where it is, is no move of the table: it
// writes the spec alone, and takes back the checks the old one had (Respec).
func RefineMove(cur *beadtype.Bead, s State, m contract.Move, closable bool) (RefineWrite, error) {
	var w RefineWrite
	var spec *beadtype.Bead
	var unrated []string // the rating labels the spec replaces
	if rs := m.Spec; rs != nil {
		// The priority stays until the next tick computes it from the rating.
		w.Text = &beadtype.Spec{Title: rs.Title, Description: rs.Description, Acceptance: rs.Acceptance(), Design: rs.Design, Priority: cur.Priority}
		if SourceOf(cur) == beadtype.Retro {
			w.Text.Description = KeepRetroTrail(cur.Description, rs.Description)
		}
		spec = &beadtype.Bead{Title: w.Text.Title, Description: w.Text.Description, AcceptanceCriteria: w.Text.Acceptance, Design: w.Text.Design}
		spec.Labels, unrated = respecLabels(cur, rs)
	}
	var action LifecycleAction
	switch m.Action {
	case "ready":
		action = LifecycleAction{Kind: MoveRefineShape, Spec: spec}
	case "plan":
		action = LifecycleAction{Kind: MoveRefineSend}
	case "defer":
		action = LifecycleAction{Kind: MoveRefineDefer}
	case "close":
		action = LifecycleAction{Kind: MoveRefineClose, EligibleToClose: closable}
	case "update":
		if spec == nil {
			return RefineWrite{}, fmt.Errorf("update requires a spec")
		}
		w.State = s
		w.Remove = append(StaleLabels(cur, spec.Labels), Respec(cur, spec)...)
		for _, l := range spec.Labels {
			if !cur.Has(l) {
				w.Add = append(w.Add, l)
			}
		}
	default:
		return RefineWrite{}, fmt.Errorf("unknown action %q", m.Action)
	}
	if action.Kind != "" {
		u, err := Apply(LifecycleInput{Bead: *cur, State: s}, action)
		if err != nil {
			return RefineWrite{}, err
		}
		w.LifecycleUpdate = u
	}
	for _, l := range unrated {
		if !slices.Contains(w.Remove, l) {
			w.Remove = append(w.Remove, l)
		}
	}
	if m.Spec != nil {
		w.State.WritePaths = slices.Compact(slices.Sorted(slices.Values(m.Spec.WritePaths)))
	}
	return w, nil
}

// respecLabels are the labels refinement's spec rs gives cur: its rating,
// size, tier and risks, with the risks its goal covers. unrated are the
// rating labels of cur they replace.
func respecLabels(cur *beadtype.Bead, rs *contract.Respec) (labels, unrated []string) {
	labels = []string{UrgentPrefix + rs.Urgent}
	if rs.Goal != "" {
		labels = append(labels, GoalPrefix+rs.Goal)
	}
	_, unrated = RatingLabels(cur, rs.Urgent, rs.Goal)
	labels = append(labels, "size:"+rs.Size)
	if rs.Advanced {
		labels = append(labels, beadtype.TierAdvanced)
	}
	return append(labels, rs.RiskLabels()...), unrated
}

// IdeaSpec is what bd files for a refinement idea, rated against the product
// brief's goals and set aside. Its priority leaves out whether main is red:
// the next tick relevels the bead.
func IdeaSpec(idea contract.Idea, goals Goals) beadtype.Spec {
	labels, _ := RatingLabels(&beadtype.Bead{}, idea.Urgent, idea.Goal)
	return beadtype.Spec{Source: beadtype.Refine, Title: idea.Title, Type: idea.Type, Description: idea.Description,
		Priority: Level(idea.Urgent == "yes", idea.Type == "bug", idea.Goal, goals, false), Status: beadtype.StatusDeferred,
		Labels: labels}
}
