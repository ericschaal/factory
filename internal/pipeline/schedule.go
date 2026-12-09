package pipeline

import (
	"cmp"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

// Candidate is a bead that Decide wants to start a run for.
type Candidate struct {
	Bead  *beadtype.Bead
	Start Start
}

// Slots is how many runs may start now.
type Slots struct {
	Global  int // free under the global cap
	Repo    int // free under this repo's cap
	Refined int // live runs on beads refinement made ready
}

// Schedule picks the candidates to start, in order. Work already in flight
// goes first (reviews, then changes), then new work in queue order: lowest
// place first (see QueueStep), a bead with no place yet after those, by
// priority, then the oldest. A new bead
// does not start while another bead with the same area: label is in flight
// (a run holds it, or it has a PR that has not merged): overlapping work
// waits for the first PR to merge, then starts from the new base branch.
// busyAreas are the areas in flight before this tick. A bead with a drop
// request never starts.
func Schedule(cands []Candidate, busyAreas map[string]string, s Slots) []Candidate {
	free := s.Global
	if s.Repo < free {
		free = s.Repo
	}
	if free <= 0 {
		return nil
	}
	rank := func(c Candidate) int {
		switch c.Bead.Stage() {
		case beadtype.StageReview:
			return 0
		case beadtype.StageChanges:
			return 1
		}
		return 2
	}
	place := func(c Candidate) (unplaced int, tag int64) {
		if c.Start.Mode != contract.ModeNew {
			return 0, 0
		}
		if s, _, err := LoadState(c.Bead); err == nil && s.Place != nil {
			return 0, s.Place.Tag
		}
		return 1, 0
	}
	slices.SortStableFunc(cands, func(a, b Candidate) int {
		ua, ta := place(a)
		ub, tb := place(b)
		return cmp.Or(
			cmp.Compare(rank(a), rank(b)),
			cmp.Compare(ua, ub),
			cmp.Compare(ta, tb),
			cmp.Compare(a.Bead.Priority, b.Bead.Priority),
			a.Bead.CreatedAt.Compare(b.Bead.CreatedAt),
			strings.Compare(a.Bead.ID, b.Bead.ID),
		)
	})
	busy := map[string]bool{}
	for a := range busyAreas {
		busy[a] = true
	}
	// While other new work waits, refinement's beads keep one run going and
	// start no more: they fill only slots nothing else wants.
	refined := func(c Candidate) bool { return c.Start.Mode == contract.ModeNew && c.Bead.Has(Refined) }
	othersWait := slices.ContainsFunc(cands, func(c Candidate) bool { return c.Start.Mode == contract.ModeNew && !c.Bead.Has(Refined) })
	refinedRuns := s.Refined
	var out []Candidate
	for _, c := range cands {
		if len(out) == free {
			break
		}
		if refined(c) && othersWait && refinedRuns >= 1 {
			continue
		}
		area := c.Bead.Area()
		if c.Start.Mode == contract.ModeNew && area != "" && busy[area] {
			continue
		}
		if c.Bead.Has(Refined) {
			refinedRuns++
		}
		if area != "" {
			busy[area] = true
		}
		out = append(out, c)
	}
	return out
}

// BusyAreas maps each area with a PR in flight to the lowest ID of a bead
// holding it: beads past stage:implement that are not closed, whatever their
// status. A bead waiting on the lead (blocked) or held by hand (in progress)
// still has an unmerged PR, so its area stays busy until the bead closes.
func BusyAreas(bs []beadtype.Bead) map[string]string {
	busy := map[string]string{}
	for i := range bs {
		b := &bs[i]
		if b.Status == beadtype.StatusClosed {
			continue
		}
		if s := b.Stage(); beadtype.InPipeline(s) && s != beadtype.StageImplement {
			Hold(busy, b)
		}
	}
	return busy
}

// AreaHolders is BusyAreas plus the areas of beads a run is working on (in
// progress, assigned to a run): the busy areas as seen from the beads alone,
// without the dispatcher's live runs.
func AreaHolders(bs []beadtype.Bead) map[string]string {
	busy := BusyAreas(bs)
	for i := range bs {
		if b := &bs[i]; b.Status == beadtype.StatusInProgress && strings.HasPrefix(b.Assignee, runrec.RunPrefix) {
			Hold(busy, b)
		}
	}
	return busy
}

// Hold records b as holding its area in busy, keeping the lowest ID when
// several beads hold one area. A bead with no area holds nothing.
func Hold(busy map[string]string, b *beadtype.Bead) {
	a := b.Area()
	if a == "" {
		return
	}
	if h, ok := busy[a]; !ok || b.ID < h {
		busy[a] = b.ID
	}
}

// AreaWait returns the bead holding the area a queued bead b waits on: b
// would start new work (stage:implement), and another bead holds its area.
// It returns "" when b does not wait on its area.
func AreaWait(b *beadtype.Bead, holders map[string]string) string {
	if b.Stage() != beadtype.StageImplement || b.Area() == "" {
		return ""
	}
	if h := holders[b.Area()]; h != b.ID {
		return h
	}
	return ""
}
