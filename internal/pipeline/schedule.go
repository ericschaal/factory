package pipeline

import (
	"cmp"
	"maps"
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
	Global int // free under the global cap
	Repo   int // free under this repo's cap
}

// Schedule picks starts in StartOrder under the caps and work reservations.
func Schedule(cands []Candidate, busy map[string]string, slots Slots) []Candidate {
	picks, _ := schedule(cands, busy, slots, false)
	return picks
}

// SchedulePaths also reserves estimated and published paths. waits records the path
// and holder for candidates skipped while a slot was still free.
func SchedulePaths(cands []Candidate, busy map[string]string, slots Slots) ([]Candidate, map[string]WorkWait) {
	return schedule(cands, busy, slots, true)
}

func schedule(cands []Candidate, busy map[string]string, slots Slots, paths bool) ([]Candidate, map[string]WorkWait) {
	free := min(slots.Global, slots.Repo)
	if free <= 0 {
		return nil, nil
	}
	cands = slices.Clone(cands)
	slices.SortStableFunc(cands, func(a, b Candidate) int { return StartOrder(a.Bead, b.Bead) })
	held := make(map[string]string, len(busy))
	maps.Copy(held, busy)
	waits := map[string]WorkWait{}
	var out []Candidate
	for _, c := range cands {
		if len(out) == free {
			break
		}
		if c.Start.Mode == contract.ModeNew {
			if w := workWait(c.Bead, held, paths); w.Holder != "" {
				if strings.HasPrefix(w.Resource, "path:") {
					waits[c.Bead.ID] = w
				}
				continue
			}
		}
		holdWork(held, c.Bead, paths)
		out = append(out, c)
	}
	return out, waits
}

// StartOrder is the order Schedule starts beads in: work already in flight
// first (reviews, then changes), then new work in the order it was filed.
func StartOrder(a, b *beadtype.Bead) int {
	return cmp.Or(cmp.Compare(startRank(a), startRank(b)), intakeOrder(a, b))
}

func startRank(b *beadtype.Bead) int {
	switch b.Stage() {
	case beadtype.StageReview:
		return 0
	case beadtype.StageChanges:
		return 1
	}
	return 2
}

// BusyWork returns reservations from beads with a PR in flight, including
// beads held by hand or waiting on the lead.
func BusyWork(bs []beadtype.Bead) map[string]string {
	busy := map[string]string{}
	for i := range bs {
		b := &bs[i]
		if b.Status != beadtype.StatusClosed && beadtype.InPipeline(b.Stage()) && b.Stage() != beadtype.StageImplement {
			HoldWork(busy, b)
		}
	}
	return busy
}

// WorkHolders also includes working runs, as observed from bead claims.
func WorkHolders(bs []beadtype.Bead) map[string]string {
	busy := BusyWork(bs)
	for i := range bs {
		b := &bs[i]
		if b.Status == beadtype.StatusInProgress && strings.HasPrefix(b.Assignee, runrec.RunPrefix) {
			HoldWork(busy, b)
		}
	}
	return busy
}

// HoldWork adds the bead's reservations, keeping the lowest holder ID.
func HoldWork(busy map[string]string, b *beadtype.Bead) {
	holdWork(busy, b, true)
}

func workPaths(b *beadtype.Bead) []string {
	s, _, _ := LoadState(b)
	return slices.Concat(s.WritePaths, s.ObservedPaths)
}

func holdWork(busy map[string]string, b *beadtype.Bead, paths bool) {
	hold := func(key string) {
		if id := busy[key]; id == "" || b.ID < id {
			busy[key] = b.ID
		}
	}
	if area := b.Area(); area != "" {
		hold("area:" + area)
	}
	if paths {
		for _, p := range workPaths(b) {
			hold("path:" + p)
		}
	}
}

type WorkWait struct {
	Resource string
	Holder   string
}

func workWait(b *beadtype.Bead, holders map[string]string, paths bool) WorkWait {
	if area := b.Area(); area != "" {
		key := "area:" + area
		if id := holders[key]; id != "" && id != b.ID {
			return WorkWait{Resource: key, Holder: id}
		}
	}
	if paths {
		for _, p := range workPaths(b) {
			key := "path:" + p
			if id := holders[key]; id != "" && id != b.ID {
				return WorkWait{Resource: key, Holder: id}
			}
		}
	}
	return WorkWait{}
}
