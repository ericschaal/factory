package pipeline

import (
	"maps"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// BoardRow is one listed bead selected for the board.
type BoardRow struct {
	Index            int
	Column           string
	DropFailed       bool
	NeedsDescription bool
}

// BoardSelection holds the visible board rows selected from a bead listing
// and the sorted, deduplicated IDs that need full records before building cards.
type BoardSelection struct {
	Rows      []BoardRow
	LookupIDs []string
}

// SelectBoardRows chooses the visible rows from all at now and computes the
// sorted, deduplicated IDs that need full records: visible closed follow-ups
// missing descriptions and origins absent from all. dropFailed marks bead IDs
// with an observed drop failure; it applies only while DropRequested is set.
func SelectBoardRows(all []beadtype.Bead, dropFailed map[string]bool, now time.Time) BoardSelection {
	listed := make(map[string]struct{}, len(all))
	for _, x := range all {
		listed[x.ID] = struct{}{}
	}
	var rows []BoardRow
	lookup := map[string]struct{}{}
	for i := range all {
		x := &all[i]
		s, _, _ := LoadState(x) // an unreadable state shows no questions
		failed := x.Has(beadtype.DropRequested) && dropFailed[x.ID]
		col := Column(x, s, failed, now)
		if col == "" {
			continue
		}
		needsDescription := x.Status == beadtype.StatusClosed && SourceOf(x) == beadtype.FollowUp && x.Description == ""
		rows = append(rows, BoardRow{
			Index:            i,
			Column:           col,
			DropFailed:       failed,
			NeedsDescription: needsDescription,
		})
		if needsDescription {
			lookup[x.ID] = struct{}{}
		}
		if id := OriginID(x); id != "" {
			if _, ok := listed[id]; !ok {
				lookup[id] = struct{}{}
			}
		}
	}
	return BoardSelection{
		Rows:      rows,
		LookupIDs: slices.Sorted(maps.Keys(lookup)),
	}
}

// BuildBoardCards builds board cards for sel from the listed beads all and any
// full records returned in provenance, applying epic titles, dependency links,
// origin provenance, and queue places.
func BuildBoardCards(sel BoardSelection, all, provenance []beadtype.Bead, now time.Time) []BoardBead {
	titles := make(map[string]string, len(all))
	for _, x := range all {
		titles[x.ID] = x.Title
	}
	byID := make(map[string]*beadtype.Bead, len(provenance))
	for i := range provenance {
		byID[provenance[i].ID] = &provenance[i]
	}
	out := make([]BoardBead, 0, len(sel.Rows))
	for _, row := range sel.Rows {
		x := all[row.Index]
		full := byID[x.ID]
		var v BoardBead
		if row.NeedsDescription && full == nil {
			v = BoardFromBrief(&x, row.Column, row.DropFailed, now)
		} else {
			if row.NeedsDescription {
				x.Description = full.Description
			}
			v = Board(&x, row.Column, row.DropFailed, now)
		}
		v.Epic = titles[x.Parent]
		out = append(out, v)
	}
	return BoardPlaces(BoardDeps(out, all, provenance), all)
}
