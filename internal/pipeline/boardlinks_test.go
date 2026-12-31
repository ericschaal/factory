package pipeline

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestBoardDepsLinks(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	dep := func(id string) beadtype.Dep { return beadtype.Dep{DependsOn: id, Type: "blocks"} }
	all := []beadtype.Bead{
		{ID: "epic", Title: "Epic", Type: "epic", Status: beadtype.StatusOpen},
		{ID: "closed-blocker", Title: "Already done", Type: "task", Status: beadtype.StatusClosed, UpdatedAt: t0},
		{ID: "a", Title: "Schema", Type: "task", Status: beadtype.StatusInProgress, Parent: "epic", Priority: 2, CreatedAt: t0,
			Labels:       []string{beadtype.StageImplement},
			Assignee:     "run-1",
			Dependencies: []beadtype.Dep{{DependsOn: "epic", Type: "parent-child"}, dep("closed-blocker")}},
		{ID: "b", Title: "API", Type: "task", Status: beadtype.StatusOpen, Parent: "epic", Priority: 2, CreatedAt: t0.Add(time.Hour),
			Dependencies: []beadtype.Dep{dep("a"), dep("a"), dep("closed-blocker"), {DependsOn: "epic", Type: "blocks"}, {DependsOn: "a", Type: "discovered-from"}}},
		{ID: "c", Title: "UI", Type: "task", Status: beadtype.StatusOpen, Priority: 1, CreatedAt: t0.Add(2 * time.Hour),
			Dependencies: []beadtype.Dep{dep("a"), dep("b")}},
		{ID: "closed-dep", Title: "Dropped follow-up", Type: "task", Status: beadtype.StatusClosed, UpdatedAt: t0,
			Dependencies: []beadtype.Dep{dep("a"), dep("b")}},
		{ID: "d", Title: "Standalone", Type: "task", Status: beadtype.StatusOpen, Priority: 3, CreatedAt: t0.Add(3 * time.Hour)},
		{ID: "dropping", Title: "Being dropped", Type: "task", Status: beadtype.StatusOpen, Priority: 2, CreatedAt: t0,
			Labels: []string{beadtype.DropRequested}, Dependencies: []beadtype.Dep{dep("d")}},
		{ID: "e", Title: "Waits on a dropping bead", Type: "task", Status: beadtype.StatusOpen, Priority: 2, CreatedAt: t0,
			Dependencies: []beadtype.Dep{dep("dropping")}},
	}
	var board []BoardBead
	for i := range all {
		col := Column(&all[i], State{}, false, t0)
		if col == "" {
			continue
		}
		board = append(board, Board(&all[i], col, false, t0))
	}
	got := BoardDeps(board, all, nil)
	byID := map[string]BoardBead{}
	for _, b := range got {
		byID[b.ID] = b
	}
	for _, tt := range []struct {
		name    string
		id      string
		waitsOn []Ref
		unlocks []Ref
	}{
		{"building bead ignores closed blocker and closed dependent", "a", nil, []Ref{{ID: "c", Title: "UI"}, {ID: "b", Title: "API"}}},
		{"middle bead deduplicates and ignores closed, parent, and non-blocks", "b", []Ref{{ID: "a", Title: "Schema"}}, []Ref{{ID: "c", Title: "UI"}}},
		{"leaf waits on two open beads", "c", []Ref{{ID: "a", Title: "Schema"}, {ID: "b", Title: "API"}}, nil},
		{"standalone unlocks no bead being dropped", "d", nil, nil},
		{"bead being dropped waits on nothing", "dropping", nil, nil},
		{"nothing waits on a bead being dropped", "e", nil, nil},
		{"closed bead has no links", "closed-blocker", nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := byID[tt.id]
			if !slices.Equal(b.WaitsOn, tt.waitsOn) {
				t.Errorf("%s WaitsOn = %+v, want %+v", tt.id, b.WaitsOn, tt.waitsOn)
			}
			if !slices.Equal(b.Unlocks, tt.unlocks) {
				t.Errorf("%s Unlocks = %+v, want %+v", tt.id, b.Unlocks, tt.unlocks)
			}
			w, u := BeadLinks(tt.id, all)
			if !slices.Equal(w, tt.waitsOn) || !slices.Equal(u, tt.unlocks) {
				t.Errorf("BeadLinks(%s) = (%+v, %+v), want (%+v, %+v)", tt.id, w, u, tt.waitsOn, tt.unlocks)
			}
		})
	}
}

func TestBoardPlaces(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 1, h, 0, 0, 0, time.UTC) }
	queued := func(id string, prio, h int) beadtype.Bead {
		return beadtype.Bead{ID: id, Status: "open", Priority: prio, CreatedAt: at(h), Labels: []string{beadtype.StageImplement}}
	}
	building := beadtype.Bead{ID: "building", Status: "in_progress", Assignee: "run-1", CreatedAt: at(0), Labels: []string{beadtype.StageImplement}}
	cases := []struct {
		name    string
		all     []beadtype.Bead
		waitsOn map[string][]Ref
		want    map[string]int
	}{
		{
			name: "start order",
			all:  []beadtype.Bead{queued("q-late-p0", 0, 3), queued("q-early-p4", 4, 1), queued("q-tie-b", 2, 2), queued("q-tie-a", 2, 2), building},
			want: map[string]int{"q-early-p4": 1, "q-tie-a": 2, "q-tie-b": 3, "q-late-p0": 4, "building": 0},
		},
		{
			name:    "waits on an open bead",
			all:     []beadtype.Bead{queued("blocked-first", 2, 1), queued("free-b", 2, 2), queued("free-c", 2, 3), building},
			waitsOn: map[string][]Ref{"blocked-first": {{ID: "building"}}},
			want:    map[string]int{"blocked-first": 0, "free-b": 1, "free-c": 2, "building": 0},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var board []BoardBead
			for i := range c.all {
				v := Board(&c.all[i], Column(&c.all[i], State{}, false, time.Time{}), false, time.Time{})
				v.WaitsOn = c.waitsOn[v.ID]
				board = append(board, v)
			}
			got := map[string]int{}
			for _, v := range BoardPlaces(board, c.all) {
				got[v.ID] = v.Place
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("places = %v, want %v", got, c.want)
			}
		})
	}
}

func TestBoardOriginPRResolution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		origin     []beadtype.Bead
		originRead bool
		brief      bool
	}{
		{name: "missing origin"},
		{name: "read empty description and origin has no PR", origin: []beadtype.Bead{{ID: "origin"}}, originRead: true},
		{name: "unread description and origin has no PR", origin: []beadtype.Bead{{ID: "origin"}}, originRead: true, brief: true},
		{
			name:   "unreadable origin metadata",
			origin: []beadtype.Bead{{ID: "origin", Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":99}`)}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &beadtype.Bead{ID: "follow-up", Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin"}}}
			build := Board
			if tc.brief {
				build = BoardFromBrief
			}
			got := BoardDeps([]BoardBead{build(b, ColDone, false, time.Time{})}, tc.origin, nil)[0]
			if got.FromPR != "" || got.FromOriginRead != tc.originRead || got.FromDescriptionUnread != tc.brief {
				t.Errorf("origin PR = %q, origin read = %v, description unread = %v; want empty PR, origin read = %v, description unread = %v",
					got.FromPR, got.FromOriginRead, got.FromDescriptionUnread, tc.originRead, tc.brief)
			}
		})
	}
}

func TestBoardDepsPrefersLaterOriginRead(t *testing.T) {
	const url = "https://github.com/acme/project/pull/349"
	withPR := beadtype.Bead{
		ID:       "origin",
		Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":1,"pr":"` + url + `"}`)},
	}
	withoutPR := beadtype.Bead{ID: "origin"}
	b := &beadtype.Bead{
		ID: "follow-up", Description: "Follow-up from the review of PR #349.",
		Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin"}},
	}
	for _, tc := range []struct {
		name   string
		listed beadtype.Bead
		later  []beadtype.Bead
		want   string
	}{
		{"matching URL added", withoutPR, []beadtype.Bead{withPR}, url},
		{"matching URL removed", withPR, []beadtype.Bead{withoutPR}, "#349"},
		{"no later result", withPR, nil, url},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card := Board(b, ColDone, false, time.Time{})
			got := BoardDeps([]BoardBead{card}, []beadtype.Bead{tc.listed}, tc.later)[0]
			if got.FromPR != tc.want || got.FromPRNumber != "#349" || !got.FromOriginRead {
				t.Errorf("origin PR = %q, number = %q, read = %v; want %q, #349, true",
					got.FromPR, got.FromPRNumber, got.FromOriginRead, tc.want)
			}
		})
	}
}
