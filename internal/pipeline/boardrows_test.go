package pipeline

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestSelectBoardRows(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * time.Hour)
	old := now.Add(-2 * DoneFor)
	from := func(id string) []beadtype.Dep {
		return []beadtype.Dep{{Type: "discovered-from", DependsOn: id}}
	}

	cases := []struct {
		name       string
		all        []beadtype.Bead
		dropFailed map[string]bool
		wantRows   []BoardRow
		wantLookup []string
	}{
		{
			name: "closed follow-ups missing descriptions and unlisted origins are sorted and deduplicated",
			all: []beadtype.Bead{
				{ID: "fu-z", Status: beadtype.StatusClosed, UpdatedAt: recent, Dependencies: from("origin-z")},
				{ID: "fu-a", Status: beadtype.StatusClosed, UpdatedAt: recent, Labels: []string{beadtype.SourcePrefix + beadtype.FollowUp}, Dependencies: from("origin-a")},
				{ID: "open-dup", Status: beadtype.StatusOpen, Dependencies: from("origin-a")},
				{ID: "fu-has-desc", Status: beadtype.StatusClosed, UpdatedAt: recent, Description: "Escaped from https://github.com/acme/project/pull/17.", Dependencies: from("origin-z")},
				{ID: "closed-planned", Status: beadtype.StatusClosed, UpdatedAt: recent, Labels: []string{beadtype.SourcePrefix + beadtype.Planned}},
				{ID: "open-fu-empty", Status: beadtype.StatusOpen, Labels: []string{beadtype.SourcePrefix + beadtype.FollowUp}},
			},
			wantRows: []BoardRow{
				{Index: 0, Column: ColDone, NeedsDescription: true},
				{Index: 1, Column: ColDone, NeedsDescription: true},
				{Index: 2, Column: ColShaping},
				{Index: 3, Column: ColDone},
				{Index: 4, Column: ColDone},
				{Index: 5, Column: ColShaping},
			},
			wantLookup: []string{"fu-a", "fu-z", "origin-a", "origin-z"},
		},
		{
			name: "hidden rows request no lookups",
			all: []beadtype.Bead{
				{ID: "epic-1", Type: "epic", Status: beadtype.StatusOpen, Dependencies: from("origin-epic")},
				{ID: "old-fu", Status: beadtype.StatusClosed, UpdatedAt: old, Labels: []string{beadtype.SourcePrefix + beadtype.FollowUp}, Dependencies: from("origin-old")},
				{ID: "old-merged", Status: beadtype.StatusClosed, UpdatedAt: old, Labels: []string{beadtype.StageMerge, Refined}},
			},
			wantRows:   nil,
			wantLookup: nil,
		},
		{
			name: "origin already in listing needs no extra read",
			all: []beadtype.Bead{
				{ID: "origin-open", Title: "Open origin", Status: beadtype.StatusOpen},
				{ID: "origin-old", Title: "Old origin", Status: beadtype.StatusClosed, UpdatedAt: old},
				{ID: "origin-epic", Title: "Epic origin", Type: "epic", Status: beadtype.StatusOpen},
				{ID: "open-from-open", Status: beadtype.StatusOpen, Dependencies: from("origin-open")},
				{ID: "open-from-old", Status: beadtype.StatusOpen, Dependencies: from("origin-old")},
				{ID: "open-from-epic", Status: beadtype.StatusOpen, Dependencies: from("origin-epic")},
			},
			wantRows: []BoardRow{
				{Index: 0, Column: ColShaping},
				{Index: 3, Column: ColShaping},
				{Index: 4, Column: ColShaping},
				{Index: 5, Column: ColShaping},
			},
			wantLookup: nil,
		},
		{
			name: "drop failure applies only with drop-requested label",
			all: []beadtype.Bead{
				{ID: "drop-failed", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageCI, beadtype.DropRequested}},
				{ID: "drop-pending", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageCI, beadtype.DropRequested}},
				{ID: "stale-event-open", Status: beadtype.StatusOpen},
				{ID: "stale-event-old-closed", Status: beadtype.StatusClosed, UpdatedAt: old, Dependencies: from("origin-hidden")},
			},
			dropFailed: map[string]bool{
				"drop-failed":            true,
				"stale-event-open":       true,
				"stale-event-old-closed": true,
			},
			wantRows: []BoardRow{
				{Index: 0, Column: ColNeedsYou, DropFailed: true},
				{Index: 1, Column: ColBuilding, DropFailed: false},
				{Index: 2, Column: ColShaping, DropFailed: false},
			},
			wantLookup: nil,
		},
		{
			name: "illegal old closed follow-up stays visible and requests lookups",
			all: []beadtype.Bead{
				{ID: "illegal-closed", Status: beadtype.StatusClosed, UpdatedAt: old, Labels: []string{beadtype.SetAside}, Dependencies: from("origin-missing")},
			},
			wantRows: []BoardRow{
				{Index: 0, Column: ColNeedsYou, NeedsDescription: true},
			},
			wantLookup: []string{"illegal-closed", "origin-missing"},
		},
		{
			name: "unreadable state does not hide visible row",
			all: []beadtype.Bead{
				{
					ID:       "bad-state",
					Status:   beadtype.StatusOpen,
					Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":99}`)},
				},
			},
			wantRows: []BoardRow{
				{Index: 0, Column: ColShaping},
			},
			wantLookup: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SelectBoardRows(tc.all, tc.dropFailed, now)
			if !slices.Equal(got.Rows, tc.wantRows) {
				t.Errorf("Rows = %+v, want %+v", got.Rows, tc.wantRows)
			}
			if !slices.Equal(got.LookupIDs, tc.wantLookup) {
				t.Errorf("LookupIDs = %q, want %q", got.LookupIDs, tc.wantLookup)
			}
		})
	}
}

func TestBuildBoardCards(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-time.Hour)
	old := now.Add(-2 * DoneFor)
	const (
		pr17  = "https://github.com/acme/project/pull/17"
		pr42  = "https://github.com/acme/project/pull/42"
		pr349 = "https://github.com/acme/project/pull/349"
	)
	metaPR := func(url string) map[string]json.RawMessage {
		return map[string]json.RawMessage{
			beadtype.MetaKey: json.RawMessage(`{"v":1,"pr":"` + url + `"}`),
		}
	}

	type cardWant struct {
		id                    string
		column                string
		epic                  string
		dropFailed            bool
		from                  *Ref
		fromPR                string
		fromPRSource          string
		fromOriginRead        bool
		fromDescriptionUnread bool
		waitsOn               []Ref
		unlocks               []Ref
		place                 int
	}

	cases := []struct {
		name       string
		all        []beadtype.Bead
		dropFailed map[string]bool
		provenance []beadtype.Bead
		want       []cardWant
	}{
		{
			name: "missing full row uses brief card while still resolving origin from provenance",
			all: []beadtype.Bead{
				{ID: "epic-1", Title: "Closed epic", Type: "epic", Status: beadtype.StatusClosed, UpdatedAt: old},
				{
					ID: "broken", Title: "Broken follow-up", Status: beadtype.StatusClosed, UpdatedAt: recent, Parent: "epic-1",
					Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin-1"}},
				},
			},
			provenance: []beadtype.Bead{
				{ID: "origin-1", Title: "Origin work", Metadata: metaPR(pr42)},
			},
			want: []cardWant{
				{
					id:                    "broken",
					column:                ColDone,
					epic:                  "Closed epic",
					from:                  &Ref{ID: "origin-1", Title: "Origin work"},
					fromPR:                pr42,
					fromPRSource:          prFromOrigin,
					fromOriginRead:        true,
					fromDescriptionUnread: true,
				},
			},
		},
		{
			name: "missing full row and missing origin keeps brief card with unread provenance",
			all: []beadtype.Bead{
				{
					ID: "broken", Title: "Broken follow-up", Status: beadtype.StatusClosed, UpdatedAt: recent,
					Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin-gone"}},
				},
			},
			want: []cardWant{
				{
					id:                    "broken",
					column:                ColDone,
					from:                  &Ref{ID: "origin-gone"},
					fromOriginRead:        false,
					fromDescriptionUnread: true,
				},
			},
		},
		{
			name: "recovered description restores full card for escaped PR, PR number, and empty description",
			all: []beadtype.Bead{
				{
					ID: "escaped", Title: "Escaped bug", Status: beadtype.StatusClosed, UpdatedAt: recent,
					Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin-1"}},
				},
				{
					ID: "review-fu", Title: "Review finding", Status: beadtype.StatusClosed, UpdatedAt: recent,
					Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin-2"}},
				},
				{
					ID: "empty-body", Title: "Empty body", Status: beadtype.StatusClosed, UpdatedAt: recent,
					Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin-1"}},
				},
			},
			provenance: []beadtype.Bead{
				{ID: "escaped", Description: "Escaped from " + pr17 + ", merged as abcdef0."},
				{ID: "review-fu", Description: "Follow-up from the review of PR #349."},
				{ID: "empty-body", Description: ""},
				{ID: "origin-1", Title: "Origin one", Metadata: metaPR(pr42)},
				{ID: "origin-2", Title: "Origin two", Metadata: metaPR(pr349)},
			},
			want: []cardWant{
				{
					id:                    "escaped",
					column:                ColDone,
					from:                  &Ref{ID: "origin-1", Title: "Origin one"},
					fromPR:                pr17,
					fromPRSource:          prFromDescription,
					fromOriginRead:        true,
					fromDescriptionUnread: false,
				},
				{
					id:                    "review-fu",
					column:                ColDone,
					from:                  &Ref{ID: "origin-2", Title: "Origin two"},
					fromPR:                pr349,
					fromPRSource:          prFromOrigin,
					fromOriginRead:        true,
					fromDescriptionUnread: false,
				},
				{
					id:                    "empty-body",
					column:                ColDone,
					from:                  &Ref{ID: "origin-1", Title: "Origin one"},
					fromPR:                pr42,
					fromPRSource:          prFromOrigin,
					fromOriginRead:        true,
					fromDescriptionUnread: false,
				},
			},
		},
		{
			name: "cards retain columns, order, epic titles, source links, deps, and queue places",
			all: []beadtype.Bead{
				{ID: "epic-open", Title: "Platform", Type: "epic", Status: beadtype.StatusOpen},
				{ID: "epic-closed", Title: "Archive", Type: "epic", Status: beadtype.StatusClosed, UpdatedAt: old},
				{ID: "old-hidden", Title: "Gone", Status: beadtype.StatusClosed, UpdatedAt: old},
				{
					ID: "drop-fail", Title: "Failed drop", Status: beadtype.StatusOpen, Parent: "epic-open",
					Labels: []string{beadtype.StageCI, beadtype.DropRequested},
				},
				{
					ID: "queued-blocked", Title: "Blocked queued", Status: beadtype.StatusOpen, Parent: "epic-open",
					Priority: 1, CreatedAt: now.Add(-3 * time.Hour),
					Labels:       []string{beadtype.StageImplement},
					Dependencies: []beadtype.Dep{{Type: "blocks", DependsOn: "blocker"}},
				},
				{
					ID: "queued-free", Title: "Ready queued", Status: beadtype.StatusOpen, Parent: "epic-open",
					Priority: 2, CreatedAt: now.Add(-2 * time.Hour),
					Labels: []string{beadtype.StageImplement},
				},
				{
					ID: "blocker", Title: "Open blocker", Status: beadtype.StatusOpen, Parent: "epic-closed",
					Priority: 2, CreatedAt: now.Add(-4 * time.Hour),
					Description:  "Follow-up from the review of PR #349.",
					Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin-listed"}},
				},
				{
					ID: "origin-listed", Title: "Listed origin", Status: beadtype.StatusClosed, UpdatedAt: recent,
					Labels: []string{beadtype.SourcePrefix + beadtype.FollowUp},
				},
				{
					ID: "done-missing", Title: "Unread done", Status: beadtype.StatusClosed, UpdatedAt: recent, Parent: "epic-closed",
					Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin-custom"}},
				},
			},
			dropFailed: map[string]bool{"drop-fail": true},
			provenance: []beadtype.Bead{
				{ID: "origin-listed", Title: "Listed origin", Status: beadtype.StatusClosed, Metadata: metaPR(pr349)},
				{ID: "origin-custom", Title: "Custom origin", Status: "in_review", Metadata: metaPR(pr42)},
			},
			want: []cardWant{
				{
					id:         "drop-fail",
					column:     ColNeedsYou,
					epic:       "Platform",
					dropFailed: true,
				},
				{
					id:      "queued-blocked",
					column:  ColQueued,
					epic:    "Platform",
					waitsOn: []Ref{{ID: "blocker", Title: "Open blocker"}},
					place:   0,
				},
				{
					id:     "queued-free",
					column: ColQueued,
					epic:   "Platform",
					place:  1,
				},
				{
					id:             "blocker",
					column:         ColShaping,
					epic:           "Archive",
					from:           &Ref{ID: "origin-listed", Title: "Listed origin"},
					fromPR:         pr349,
					fromPRSource:   prFromOrigin,
					fromOriginRead: true,
					unlocks:        []Ref{{ID: "queued-blocked", Title: "Blocked queued"}},
				},
				{
					id:     "origin-listed",
					column: ColDone,
				},
				{
					id:                    "done-missing",
					column:                ColDone,
					epic:                  "Archive",
					from:                  &Ref{ID: "origin-custom", Title: "Custom origin"},
					fromPR:                pr42,
					fromPRSource:          prFromOrigin,
					fromOriginRead:        true,
					fromDescriptionUnread: true,
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.all)
			sel := SelectBoardRows(tc.all, tc.dropFailed, now)
			got := BuildBoardCards(sel, tc.all, tc.provenance, now)
			if len(got) != len(tc.want) {
				t.Fatalf("len(cards) = %d, want %d\ngot = %+v", len(got), len(tc.want), got)
			}
			for i, w := range tc.want {
				c := got[i]
				if c.ID != w.id || c.Column != w.column || c.Epic != w.epic || c.DropFailed != w.dropFailed {
					t.Errorf("card[%d] = (ID=%q Col=%q Epic=%q DropFailed=%v), want (ID=%q Col=%q Epic=%q DropFailed=%v)",
						i, c.ID, c.Column, c.Epic, c.DropFailed, w.id, w.column, w.epic, w.dropFailed)
				}
				if (c.From == nil) != (w.from == nil) || (c.From != nil && *c.From != *w.from) {
					t.Errorf("card[%d] (%s) From = %+v, want %+v", i, c.ID, c.From, w.from)
				}
				if c.FromPR != w.fromPR || c.FromPRSource != w.fromPRSource ||
					c.FromOriginRead != w.fromOriginRead || c.FromDescriptionUnread != w.fromDescriptionUnread {
					t.Errorf("card[%d] (%s) provenance = (PR=%q src=%q originRead=%v descUnread=%v), want (PR=%q src=%q originRead=%v descUnread=%v)",
						i, c.ID, c.FromPR, c.FromPRSource, c.FromOriginRead, c.FromDescriptionUnread,
						w.fromPR, w.fromPRSource, w.fromOriginRead, w.fromDescriptionUnread)
				}
				if !slices.Equal(c.WaitsOn, w.waitsOn) || !slices.Equal(c.Unlocks, w.unlocks) || c.Place != w.place {
					t.Errorf("card[%d] (%s) links/place = (WaitsOn=%+v Unlocks=%+v Place=%d), want (WaitsOn=%+v Unlocks=%+v Place=%d)",
						i, c.ID, c.WaitsOn, c.Unlocks, c.Place, w.waitsOn, w.unlocks, w.place)
				}
			}
			for i := range tc.all {
				if tc.all[i].Description != before[i].Description {
					t.Errorf("all[%d].Description mutated to %q, want %q", i, tc.all[i].Description, before[i].Description)
				}
			}
		})
	}
}
