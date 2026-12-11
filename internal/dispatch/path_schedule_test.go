package dispatch

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

func TestE2EPathScheduling(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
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

func TestE2EPathHoldsLeaveRoomForAutoQueue(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	h := newHarness(t, 1, false)
	g := *h.global
	g.PathScheduling = true
	h.d.SetGlobal(&g)

	lead := h.bead("Needs a lead decision", "shared.txt", "old", "area:first")
	queued := h.bead("Already queued for the same file", "shared.txt", "next", "area:second")
	backlog := h.bead("Backlog work for the same file", "shared.txt", "later", "area:third")
	independent := h.bead("Backlog work on another file", "other.txt", "other", "area:fourth")
	held := pipeline.State{V: pipeline.StateVersion, WritePaths: []string{"shared.txt"}}
	separate := pipeline.State{V: pipeline.StateVersion, WritePaths: []string{"other.txt"}}
	updates := map[string]beads.Update{
		lead:        {Status: beads.StatusBlocked, Remove: []string{beads.StageImplement}, Add: []string{beads.StageReview, beads.NeedsHuman}, State: held},
		queued:      {State: held},
		backlog:     {Remove: []string{beads.StageImplement}, Add: []string{beads.Ready, pipeline.Refined}, State: held},
		independent: {Remove: []string{beads.StageImplement}, Add: []string{beads.Ready, pipeline.Refined}, State: separate},
	}
	for id, u := range updates {
		if id == backlog || id == independent {
			run(t, h.repo, "bd", "update", id, "--design", "One file. Out of scope: everything else.")
		}
		if err := h.bd.Update(h.ctx, id, "eric", u); err != nil {
			t.Fatal(err)
		}
	}

	h.until("disjoint backlog bead queues and builds while the lead is deciding", 10, func() bool {
		return len(h.beadEvents(independent, events.BeadQueued)) == 1 && h.show(independent).Stage() != beads.StageImplement
	})
	if h.show(queued).Stage() != beads.StageImplement || h.show(backlog).Stage() != "" {
		t.Fatal("overlapping work advanced while the lead was deciding")
	}
	if err := h.bd.Close(h.ctx, lead, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	h.until("original queued bead builds after the hold is released", 10, func() bool {
		return h.show(queued).Stage() != beads.StageImplement
	})
}
