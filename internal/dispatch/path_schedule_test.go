package dispatch

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

func TestE2EPathScheduling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enforce bool
	}{
		{name: "shadow"},
		{name: "enforce", enforce: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 2, false)
			g := *h.global
			g.PathScheduling = tc.enforce
			h.d.SetGlobal(&g)
			lead := h.bead("Needs a decision", "shared.txt", "old", "area:first")
			overlap := h.bead("Edit the same file", "shared.txt", "new", "area:second")
			independent := h.bead("Edit another file", "other.txt", "other", "area:third")
			for id, path := range map[string]string{lead: "shared.txt", overlap: "shared.txt", independent: "other.txt"} {
				state := pipeline.State{V: pipeline.StateVersion, WritePaths: []string{path}}
				u := beads.Update{State: state}
				if id == lead {
					u.Status = beads.StatusBlocked
					u.Remove = []string{beads.StageImplement}
					u.Add = []string{beads.StageReview, beads.NeedsHuman}
				}
				if err := h.bd.Update(h.ctx, id, "eric", u); err != nil {
					t.Fatal(err)
				}
			}

			h.until("disjoint bead starts", 10, func() bool {
				return h.show(independent).Stage() != beads.StageImplement
			})
			if !h.r.Log.Seen(overlap, events.PathOverlap, "path:shared.txt held by "+lead) {
				t.Fatal("missing shadow observation for overlapping bead")
			}
			if !tc.enforce {
				h.until("overlapping bead starts in shadow mode", 10, func() bool {
					return h.show(overlap).Stage() != beads.StageImplement
				})
				return
			}
			if b := h.show(overlap); b.Stage() != beads.StageImplement || b.Status != beads.StatusOpen {
				t.Fatalf("overlapping bead started while holder waited for the lead: %+v", b)
			}
			if status := Status(h.ctx, &g, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(status, "waiting on path:shared.txt, held by "+lead) {
				t.Fatalf("status did not report the path reservation:\n%s", status)
			}
			if err := h.bd.Close(h.ctx, lead, "eric", "done"); err != nil {
				t.Fatal(err)
			}
			h.until("overlapping bead starts after the holder closes", 10, func() bool {
				return h.show(overlap).Stage() != beads.StageImplement
			})
		})
	}
}
