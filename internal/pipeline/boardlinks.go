package pipeline

import (
	"cmp"
	"slices"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// boardLinks builds the open-bead blocks graph from all: for each open
// (non-closed, non-epic) bead, the open beads it waits on and the open beads
// that wait on it.
func boardLinks(all []beadtype.Bead) (open map[string]beadtype.Bead, waitsOn, unlocks map[string][]Ref) {
	open = make(map[string]beadtype.Bead, len(all))
	for _, b := range all {
		if b.Status == beadtype.StatusClosed || b.Type == "epic" {
			continue
		}
		open[b.ID] = b
	}
	waitsOn = map[string][]Ref{}
	unlocks = map[string][]Ref{}
	// A bead being dropped neither waits on nor unlocks anything.
	for _, b := range open {
		if b.Has(beadtype.DropRequested) {
			continue
		}
		seen := map[string]bool{}
		for _, dep := range b.Dependencies {
			if dep.Type != "blocks" || dep.DependsOn == b.Parent || dep.DependsOn == b.ID || seen[dep.DependsOn] {
				continue
			}
			target, ok := open[dep.DependsOn]
			if !ok || target.Has(beadtype.DropRequested) {
				continue
			}
			seen[dep.DependsOn] = true
			waitsOn[b.ID] = append(waitsOn[b.ID], Ref{ID: target.ID, Title: target.Title})
			unlocks[target.ID] = append(unlocks[target.ID], Ref{ID: b.ID, Title: b.Title})
		}
	}
	cmpRef := func(a, b Ref) int {
		ba, bb := open[a.ID], open[b.ID]
		return cmp.Or(
			cmp.Compare(ba.Priority, bb.Priority),
			ba.CreatedAt.Compare(bb.CreatedAt),
			cmp.Compare(a.ID, b.ID),
		)
	}
	for id := range waitsOn {
		slices.SortFunc(waitsOn[id], cmpRef)
	}
	for id := range unlocks {
		slices.SortFunc(unlocks[id], cmpRef)
	}
	return open, waitsOn, unlocks
}

// BeadLinks returns the open beads id waits on and the open beads that wait on
// it, from the blocks links among open beads in all.
func BeadLinks(id string, all []beadtype.Bead) (waitsOn, unlocks []Ref) {
	_, w, u := boardLinks(all)
	return w[id], u[id]
}

// BoardDeps fills the dependency links and resolves origins, preferring the
// later provenance reads over the listing.
func BoardDeps(board []BoardBead, all, provenance []beadtype.Bead) []BoardBead {
	res := slices.Clone(board)
	open, waitsOn, unlocks := boardLinks(all)
	byID := make(map[string]*beadtype.Bead, len(all)+len(provenance))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	for i := range provenance {
		byID[provenance[i].ID] = &provenance[i]
	}
	for i := range res {
		if from := res[i].From; from != nil {
			if origin := byID[from.ID]; origin != nil {
				res[i].SetOrigin(origin)
			}
		}
		res[i].WaitsOn = waitsOn[res[i].ID]
		res[i].Unlocks = unlocks[res[i].ID]
		if res[i].Created.IsZero() {
			res[i].Created = open[res[i].ID].CreatedAt
		}
	}
	return res
}

// BoardPlaces fills each Queued bead's Place, from the beads in all. A bead
// that waits on an open bead (WaitsOn, so call it after BoardDeps) cannot
// start, so it has no place.
func BoardPlaces(board []BoardBead, all []beadtype.Bead) []BoardBead {
	res := slices.Clone(board)
	byID := make(map[string]*beadtype.Bead, len(all))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	var queued []*beadtype.Bead
	at := map[string]int{}
	for i, v := range res {
		if b, ok := byID[v.ID]; ok && v.Column == ColQueued && len(v.WaitsOn) == 0 {
			queued = append(queued, b)
			at[v.ID] = i
		}
	}
	slices.SortStableFunc(queued, StartOrder)
	for n, b := range queued {
		res[at[b.ID]].Place = n + 1
	}
	return res
}
