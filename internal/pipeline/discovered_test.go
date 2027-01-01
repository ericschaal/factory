package pipeline

import (
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestFiledDiscoveredLookup(t *testing.T) {
	linkedTo := func(source string) []beadtype.Dep {
		return []beadtype.Dep{{Type: "discovered-from", DependsOn: source}}
	}
	cases := []struct {
		name   string
		from   string
		all    []beadtype.Bead
		known  map[string]string
		title  string
		wantID string
		wantOK bool
	}{
		{
			name:  "empty index misses",
			from:  "source-a",
			title: "Fix lint",
		},
		{
			name:   "open repository bead matches case-insensitively",
			from:   "source-a",
			all:    []beadtype.Bead{{ID: "repo-1", Title: "Fix Lint", Status: beadtype.StatusOpen}},
			title:  "fix lint",
			wantID: "repo-1",
			wantOK: true,
		},
		{
			name: "open repository bead is reused across sources",
			from: "source-a",
			all: []beadtype.Bead{{
				ID:           "repo-open-other",
				Title:        "Fix Lint",
				Status:       beadtype.StatusOpen,
				Dependencies: linkedTo("source-b"),
			}},
			title:  "FIX LINT",
			wantID: "repo-open-other",
			wantOK: true,
		},
		{
			name: "in-progress repository bead is reused across sources",
			from: "source-a",
			all: []beadtype.Bead{{
				ID:           "repo-wip",
				Title:        "Fix Lint",
				Status:       beadtype.StatusInProgress,
				Dependencies: linkedTo("source-b"),
			}},
			title:  "fix lint",
			wantID: "repo-wip",
			wantOK: true,
		},
		{
			name: "closed repository bead linked to current source is reused",
			from: "source-a",
			all: []beadtype.Bead{{
				ID:           "repo-2",
				Title:        "Drop legacy flag",
				Status:       beadtype.StatusClosed,
				Dependencies: linkedTo("source-a"),
			}},
			title:  "DROP LEGACY FLAG",
			wantID: "repo-2",
			wantOK: true,
		},
		{
			name:   "closed repository bead without discovery link is ignored",
			from:   "source-a",
			all:    []beadtype.Bead{{ID: "repo-closed", Title: "Drop legacy flag", Status: beadtype.StatusClosed}},
			title:  "DROP LEGACY FLAG",
			wantID: "",
			wantOK: false,
		},
		{
			name: "closed repository bead linked to another source is ignored",
			from: "source-a",
			all: []beadtype.Bead{{
				ID:           "repo-closed-other",
				Title:        "Drop legacy flag",
				Status:       beadtype.StatusClosed,
				Dependencies: linkedTo("source-b"),
			}},
			title:  "drop legacy flag",
			wantID: "",
			wantOK: false,
		},
		{
			name: "closed repository bead with non-discovery link to current source is ignored",
			from: "source-a",
			all: []beadtype.Bead{{
				ID:           "repo-closed-blocks",
				Title:        "Drop legacy flag",
				Status:       beadtype.StatusClosed,
				Dependencies: []beadtype.Dep{{Type: "blocks", DependsOn: "source-a"}},
			}},
			title:  "drop legacy flag",
			wantID: "",
			wantOK: false,
		},
		{
			name: "closed repository bead is ignored when source is empty",
			from: "",
			all: []beadtype.Bead{{
				ID:           "repo-closed-empty",
				Title:        "Drop legacy flag",
				Status:       beadtype.StatusClosed,
				Dependencies: linkedTo(""),
			}},
			title:  "drop legacy flag",
			wantID: "",
			wantOK: false,
		},
		{
			name: "unrelated closed bead does not overwrite earlier open match",
			from: "source-a",
			all: []beadtype.Bead{
				{ID: "repo-open", Title: "Fix Lint", Status: beadtype.StatusOpen},
				{ID: "repo-closed", Title: "fix lint", Status: beadtype.StatusClosed},
			},
			title:  "FIX LINT",
			wantID: "repo-open",
			wantOK: true,
		},
		{
			name: "colliding matching repository titles keep last match in list order",
			from: "source-a",
			all: []beadtype.Bead{
				{ID: "repo-first", Title: "Fix Lint", Status: beadtype.StatusOpen},
				{ID: "repo-second", Title: "fix lint", Status: beadtype.StatusClosed, Dependencies: linkedTo("source-a")},
			},
			title:  "FIX LINT",
			wantID: "repo-second",
			wantOK: true,
		},
		{
			name: "earlier-round ID wins over repository match",
			from: "source-a",
			all: []beadtype.Bead{
				{ID: "repo-open", Title: "Rename the helper", Status: beadtype.StatusOpen},
			},
			known:  map[string]string{"rename the helper": "earlier-1"},
			title:  "RENAME THE HELPER",
			wantID: "earlier-1",
			wantOK: true,
		},
		{
			name: "earlier-round ID matches case-insensitively after repository bead is renamed",
			from: "source-a",
			all: []beadtype.Bead{
				{ID: "earlier-1", Title: "Rename the helper to what it does", Status: beadtype.StatusOpen},
			},
			known:  map[string]string{"Rename The Helper": "earlier-1"},
			title:  "rename the helper",
			wantID: "earlier-1",
			wantOK: true,
		},
		{
			name:   "different title misses",
			from:   "source-a",
			all:    []beadtype.Bead{{ID: "repo-1", Title: "Fix lint", Status: beadtype.StatusOpen}},
			known:  map[string]string{"drop flag": "earlier-2"},
			title:  "Add timeout",
			wantID: "",
			wantOK: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			idx := NewFiledDiscovered(c.from, c.all, c.known)
			gotID, gotOK := idx.Lookup(c.title)
			if gotID != c.wantID || gotOK != c.wantOK {
				t.Errorf("Lookup(%q) = (%q, %v), want (%q, %v)", c.title, gotID, gotOK, c.wantID, c.wantOK)
			}
		})
	}
}

func TestFiledDiscoveredRecord(t *testing.T) {
	all := []beadtype.Bead{
		{ID: "repo-closed", Title: "New Bug", Status: beadtype.StatusClosed},
	}
	known := map[string]string{"earlier item": "earlier-1"}
	idx := NewFiledDiscovered("source-a", all, known)
	if id, ok := idx.Lookup("New Bug"); ok || id != "" {
		t.Fatalf("before Record: Lookup = (%q, %v), want miss", id, ok)
	}

	idx.Record("New Bug", "repo-9")
	if id, ok := idx.Lookup("new bug"); !ok || id != "repo-9" {
		t.Errorf("after Record: Lookup(%q) = (%q, %v), want (%q, true)", "new bug", id, ok, "repo-9")
	}
	if id, ok := idx.Lookup("other"); ok || id != "" {
		t.Errorf("unrelated Lookup = (%q, %v), want miss", id, ok)
	}
	if _, mutated := known["new bug"]; mutated {
		t.Errorf("Record mutated caller's known map: %v", known)
	}

	var zero FiledDiscovered
	zero.Record("Zero Value", "repo-10")
	if id, ok := zero.Lookup("zero value"); !ok || id != "repo-10" {
		t.Errorf("zero-value Record/Lookup = (%q, %v), want (%q, true)", id, ok, "repo-10")
	}
}

func TestDiscoveredSpec(t *testing.T) {
	cases := []struct {
		name           string
		from           string
		spec           contract.BeadSpec
		wantAcceptance string
	}{
		{
			name: "preserves fields, source link and acceptance checklist",
			from: "source-a",
			spec: contract.BeadSpec{
				Title:       "Fix retry leak",
				Type:        "bug",
				Priority:    1,
				Description: "Retries keep the old timer alive.",
				Criteria:    []string{"Stop timer on retry", "Regression test passes"},
				Design:      "Stop the timer before looping in internal/dispatch/retry.go.",
			},
			wantAcceptance: "- [ ] Stop timer on retry\n- [ ] Regression test passes\n",
		},
		{
			name: "empty criteria leaves acceptance empty",
			from: "source-b",
			spec: contract.BeadSpec{
				Title:       "Drop dead helper",
				Type:        "chore",
				Priority:    3,
				Description: "Nothing calls it.",
				Design:      "Delete helper in internal/dispatch.",
			},
			wantAcceptance: "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DiscoveredSpec(c.from, c.spec)
			if got.Source != beadtype.FollowUp {
				t.Errorf("Source = %q, want %q", got.Source, beadtype.FollowUp)
			}
			if got.Title != c.spec.Title || got.Type != c.spec.Type || got.Priority != c.spec.Priority ||
				got.Description != c.spec.Description || got.Design != c.spec.Design {
				t.Errorf("spec = %+v, want fields from %+v", got, c.spec)
			}
			if got.Acceptance != c.wantAcceptance {
				t.Errorf("Acceptance = %q, want %q", got.Acceptance, c.wantAcceptance)
			}
			if !slices.Equal(got.Deps, []string{beadtype.DiscoveredFrom(c.from)}) {
				t.Errorf("Deps = %q, want [%q]", got.Deps, beadtype.DiscoveredFrom(c.from))
			}
			if len(got.Labels) != 0 || len(got.Metadata) != 0 {
				t.Errorf("unexpected labels/metadata: labels=%v metadata=%v", got.Labels, got.Metadata)
			}
		})
	}
}
