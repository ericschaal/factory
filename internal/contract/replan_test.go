package contract

import (
	"strings"
	"testing"
)

func TestReplanBrief(t *testing.T) {
	in := ReplanInput{ID: "b-1", Title: "Export run history", Type: "feature", Priority: 2,
		Description: "Export runs.\n\n## Open questions\n\n1. stale", Round: 1,
		Questions: []Question{{Proposal: "I'll use CSV.", Ask: "CSV or JSON?", Options: []Option{{Choice: "CSV", Consequence: "sheets"}, {Choice: "JSON", Consequence: "scripts"}}, Pick: "A", Why: "people asked."}},
		Answer:    "The lead's answers for the planner:\n\n1. CSV or JSON?\n   B) JSON\n",
		Epic:      "e-1 — History", Siblings: []string{"b-2 — Show history"}}
	got := in.Brief()
	for _, want := range []string{"# Replan b-1", "round 1 of 2", "Export runs.", "1. I'll use CSV.\n\nCSV or JSON?", "A) CSV: sheets", "## The lead's answers\n\n1. CSV or JSON?\n   B) JSON", "## Its epic: e-1 — History", "- b-2 — Show history"} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "stale") {
		t.Errorf("brief keeps the old questions section:\n%s", got)
	}
	in.Round = 2
	if !strings.Contains(in.Brief(), "This is the last round") {
		t.Error("the last round is not said")
	}
}
