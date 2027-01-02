package pipeline

import (
	"cmp"
	"fmt"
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
	Global   int // free under the global cap
	Repo     int // free under this repo's cap
	TartCap  int // set only when this repo needs a Mac for bead runs
	TartBusy int
}

// UsesTart keeps planning and probes on Docker, even for a macOS repo.
func UsesTart(image, skill string) bool {
	return image != "" && (skill == runrec.SkillImplement || skill == runrec.SkillReview)
}

// ResolveTart refuses to turn a project setting into an arbitrary VM clone.
func ResolveTart(alias string, images map[string]string) (string, error) {
	if alias == "" {
		return "", nil
	}
	image := images[alias]
	if image == "" {
		return "", fmt.Errorf("requested Tart image %q has no approved local template in [tart.images]", alias)
	}
	return image, nil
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
	if slots.TartCap > 0 {
		free = min(free, slots.TartCap-slots.TartBusy)
	}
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

// Tick is what a tick knows when it picks the waiting beads to start.
type Tick struct {
	Candidates []Candidate
	Ready      map[string]bool   // IDs of the beads whose dependencies are met
	Held       map[string]string // reservations of work in flight, as WorkHolders returns
	Slots      Slots
	RefineDue  bool     // a refinement round is due
	RefineRoom bool     // the due round may make a bead ready
	LastTurn   SlotTurn // who took the last contested slot
	Paths      bool     // path scheduling is on
}

// PathOverlap is a bead that area scheduling starts while Holder holds one of
// its paths.
type PathOverlap struct {
	Bead *beadtype.Bead
	WorkWait
}

// Starts holds the proposed runs in start order, overlaps to report and
// the proposed turn for a contested slot.
type Starts struct {
	Picks    []Candidate
	Overlaps []PathOverlap
	Turn     SlotTurn
}

// PickStarts picks the ready candidates to start under the caps and
// reservations, sharing the slots with a due refinement round by TakeTurns.
// Overlaps are those of the area-only picks whichever mode is on, so turning
// path scheduling on does not change what is reported.
func PickStarts(w Tick) Starts {
	var ready []Candidate
	for _, c := range w.Candidates {
		if w.Ready[c.Bead.ID] {
			ready = append(ready, c)
		}
	}
	free := min(w.Slots.Global, w.Slots.Repo)
	takeTurns := func(picks []Candidate) ([]Candidate, SlotTurn) {
		return TakeTurns(picks, free, w.RefineDue, w.RefineRoom, w.LastTurn)
	}
	picks, turn := takeTurns(Schedule(ready, w.Held, w.Slots))
	pathPicks, waits := SchedulePaths(ready, w.Held, w.Slots)
	var overlaps []PathOverlap
	for _, c := range picks {
		if wait, ok := waits[c.Bead.ID]; ok {
			overlaps = append(overlaps, PathOverlap{Bead: c.Bead, WorkWait: wait})
		}
	}
	if w.Paths {
		picks, turn = takeTurns(pathPicks)
	}
	return Starts{Picks: picks, Overlaps: overlaps, Turn: turn}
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
