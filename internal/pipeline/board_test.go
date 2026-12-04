package pipeline

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestColumn(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"filed", beadtype.Bead{Status: "open"}, ColBacklog},
		{"deferred", beadtype.Bead{Status: "deferred"}, ColBacklog},
		{"ready", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready}}, ColBacklog},
		{"selected, not taken", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, ColSelected},
		{"a run holds it", beadtype.Bead{Status: "in_progress", Assignee: "run-1", Labels: []string{beadtype.StageImplement}}, ColImplementing},
		{"sent back for changes", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageChanges}}, ColImplementing},
		{"ci", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI}}, ColCI},
		{"review", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageReview}}, ColReview},
		{"merge, waiting on the lead", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageMerge, beadtype.NeedsHuman}}, ColMerge},
		{"closed today", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-time.Hour)}, ColDone},
		{"closed long ago", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-DoneFor - time.Hour)}, ""},
		{"epic", beadtype.Bead{Status: "open", Type: "epic"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Column(&tt.b, now); got != tt.want {
				t.Errorf("Column = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBoard(t *testing.T) {
	ready := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s", beadtype.AllowWorkflows}}
	v := Board(&ready, ColBacklog)
	if !v.Selectable || v.Seen != Hash(&ready) || v.Size != "s" || len(v.Risks) != 1 || v.NotWhy != "" {
		t.Errorf("ready bead: %+v", v)
	}
	edited := ready
	edited.Design = "x.go"
	if v := Board(&edited, ColBacklog); v.Selectable || v.Seen != "" || !strings.Contains(v.NotWhy, "out of scope") {
		t.Errorf("a ready bead edited below the bar: %+v", v)
	}
	filed := beadtype.Bead{ID: "b-2", Status: "open"}
	if v := Board(&filed, ColBacklog); v.Selectable || v.NotWhy != "" {
		t.Errorf("a bead filed for more planning: %+v", v)
	}
	staged := ready
	staged.Labels = append(slices.Clone(ready.Labels), beadtype.StageImplement)
	if v := Board(&staged, ColSelected); v.Selectable {
		t.Errorf("a selected bead is selectable: %+v", v)
	}
}
