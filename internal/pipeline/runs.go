package pipeline

import (
	"sort"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/runrec"
)

// ---- scheduling ----

// Candidate is a bead that Decide wants to start a run for.
type Candidate struct {
	Bead  *beads.Bead
	Start Start
}

// Slots is how many runs may start now.
type Slots struct {
	Global int // free under the global cap
	Repo   int // free under this repo's cap
}

// Schedule picks the candidates to start, in order. Work already in flight
// goes first (reviews, then changes), then new work by priority. A new bead
// does not start while another bead with the same area: label is in flight
// (a run holds it, or it has a PR that has not merged): overlapping work
// waits for the first PR to merge, then starts from the new base branch.
// busyAreas are the areas in flight before this tick.
func Schedule(cands []Candidate, busyAreas map[string]bool, s Slots) []Candidate {
	free := s.Global
	if s.Repo < free {
		free = s.Repo
	}
	if free <= 0 {
		return nil
	}
	rank := func(c Candidate) int {
		switch c.Bead.Stage() {
		case beads.StageReview:
			return 0
		case beads.StageChanges:
			return 1
		}
		return 2
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		if a.Bead.Priority != b.Bead.Priority {
			return a.Bead.Priority < b.Bead.Priority
		}
		if !a.Bead.CreatedAt.Equal(b.Bead.CreatedAt) {
			return a.Bead.CreatedAt.Before(b.Bead.CreatedAt)
		}
		return a.Bead.ID < b.Bead.ID
	})
	busy := map[string]bool{}
	for a := range busyAreas {
		busy[a] = true
	}
	var out []Candidate
	for _, c := range cands {
		if len(out) == free {
			break
		}
		area := c.Bead.Area()
		if c.Start.Mode == "new" && area != "" && busy[area] {
			continue
		}
		if area != "" {
			busy[area] = true
		}
		out = append(out, c)
	}
	return out
}

// BusyAreas are the areas with a PR in flight: those of beads past
// stage:implement that are not closed, whatever their status. A bead waiting
// on the lead (blocked) or held by hand (in progress) still has an unmerged PR,
// so its area stays busy until the bead closes.
func BusyAreas(bs []beads.Bead) map[string]bool {
	busy := map[string]bool{}
	for i := range bs {
		b := &bs[i]
		if b.Status == "closed" || b.Area() == "" {
			continue
		}
		switch b.Stage() {
		case beads.StageCI, beads.StageReview, beads.StageChanges, beads.StageMerge:
			busy[b.Area()] = true
		}
	}
	return busy
}

// ---- run outcomes ----

// Exit is how a run's process ended, as the supervisor saw it.
type Exit struct {
	Result   agent.Result
	TimedOut bool // killed at the run timeout
	Lost     bool // the dispatcher restarted or stopped while it ran
}

// Outcome kinds.
const (
	Advanced     = "advanced"      // the run met the contract and moved the bead on
	Escalated    = "escalated"     // the run met the contract and asked the lead
	Failed       = "failed"        // no outcome: crash or timeout
	Interrupted  = "interrupted"   // no outcome, not the run's fault: limit or restart
	ResumeFailed = "resume-failed" // the author's session was gone; start fresh
)

// Outcome is what a finished run means for its bead.
type Outcome struct {
	Kind   string
	Mode   string         // dispatcher record mode for Failed and Interrupted
	Record *runrec.Record // the run's own record, for Advanced and Escalated
	// Failures counts this failure and the ones just before it at this stage.
	Failures int
	// Escalate: the second failure in a row; the bead goes to the lead.
	Escalate bool
}

// Classify judges a finished run from the bead's state after it, never from
// the exit code: the outcome contract is a bd write, so bd is the truth.
func Classify(run string, after *beads.Bead, h *runrec.History, e Exit) Outcome {
	if after.Status == "in_progress" && after.Assignee == run {
		switch {
		case e.Result.ResumeFailed:
			return Outcome{Kind: ResumeFailed}
		case e.Result.Limit || e.Lost:
			return Outcome{Kind: Interrupted, Mode: runrec.ModeInterrupted}
		}
		mode := runrec.ModeCrash
		if e.TimedOut {
			mode = runrec.ModeTimeout
		}
		n := h.RecentFailures() + 1
		return Outcome{Kind: Failed, Mode: mode, Failures: n, Escalate: n >= 2}
	}
	rec := h.Latest(func(r *runrec.Record) bool { return r.Run() == run })
	if after.Has(beads.NeedsHuman) && after.Status == "blocked" {
		return Outcome{Kind: Escalated, Record: rec}
	}
	return Outcome{Kind: Advanced, Record: rec}
}
