package pipeline

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// updateGuideMarker is the marker beads already filed carry for the follow-up
// "Update guide" of source-a.
const updateGuideMarker = `"c556b4a7bcfd7bd3b9d1e3c51e2fe2759f69ab50142bd10da5e2f5a2c7c1fc44"`

func TestFiledFollowups(t *testing.T) {
	marked := map[string]json.RawMessage{"factory.followup": json.RawMessage(updateGuideMarker)}
	from := func(source string) []beadtype.Dep {
		return []beadtype.Dep{{Type: "discovered-from", DependsOn: source}}
	}
	for _, c := range []struct {
		name string
		all  []beadtype.Bead
		want bool
	}{
		{name: "no beads"},
		{name: "open, same title", want: true,
			all: []beadtype.Bead{{Title: "Update guide", Status: beadtype.StatusOpen}}},
		{name: "open, same title, another source", want: true,
			all: []beadtype.Bead{{Title: "Update guide", Status: beadtype.StatusOpen, Dependencies: from("source-b")}}},
		{name: "closed, marked, title changed", want: true,
			all: []beadtype.Bead{{Title: "Guide work completed", Status: beadtype.StatusClosed, Metadata: marked}}},
		{name: "closed, unmarked, linked to the source, same title", want: true,
			all: []beadtype.Bead{{Title: "Update guide", Status: beadtype.StatusClosed, Dependencies: from("source-a")}}},
		{name: "closed, unmarked, linked to the source, other title",
			all: []beadtype.Bead{{Title: "Guide work completed", Status: beadtype.StatusClosed, Dependencies: from("source-a")}}},
		{name: "closed, unmarked, other link to the source, same title",
			all: []beadtype.Bead{{Title: "Update guide", Status: beadtype.StatusClosed, Dependencies: []beadtype.Dep{{Type: "blocks", DependsOn: "source-a"}}}}},
		{name: "closed, same title, another source",
			all: []beadtype.Bead{{Title: "Update guide", Status: beadtype.StatusClosed, Dependencies: from("source-b")}}},
		{name: "closed, marked for another follow-up, link and title match",
			all: []beadtype.Bead{{Title: "Update guide", Status: beadtype.StatusClosed, Dependencies: from("source-a"),
				Metadata: map[string]json.RawMessage{"factory.followup": json.RawMessage(`"other"`)}}}},
		{name: "closed, same title, no link",
			all: []beadtype.Bead{{Title: "Update guide", Status: beadtype.StatusClosed}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NewFiledFollowups(c.all).Has("source-a", "Update guide"); got != c.want {
				t.Errorf("Has = %v, want %v", got, c.want)
			}
		})
	}
}

func TestFiledFollowupsAdd(t *testing.T) {
	f := NewFiledFollowups(nil)
	f.Add("source-a", "Update guide")
	if !f.Has("source-a", "Update guide") {
		t.Error("an added follow-up is not filed")
	}
	if f.Has("source-b", "Update guide") {
		t.Error("another source's follow-up is filed")
	}
}

func TestFoundSpec(t *testing.T) {
	sp := FoundSpec("source-a", runrec.Bead{Title: "Update guide", Type: "bug", Priority: 2, Description: "why", DiscoveredFrom: "source-a"})
	if got := string(sp.Metadata["factory.followup"]); got != updateGuideMarker || len(sp.Metadata) != 1 {
		t.Errorf("Metadata = %s, want only factory.followup = %s", sp.Metadata, updateGuideMarker)
	}
	if sp.Source != beadtype.FollowUp || sp.Title != "Update guide" || sp.Type != "bug" || sp.Priority != 2 || sp.Description != "why" {
		t.Errorf("spec = %+v", sp)
	}
	if !slices.Equal(sp.Deps, []string{"discovered-from:source-a"}) {
		t.Errorf("Deps = %q", sp.Deps)
	}
	if sp := FoundSpec("source-a", runrec.Bead{Title: "Update guide"}); len(sp.Deps) != 0 {
		t.Errorf("no source link: Deps = %q", sp.Deps)
	}
}
