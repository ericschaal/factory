package dispatch

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// The charter becomes the brief's purpose once; after that the brief is the
// product owner's, a cleared one stays cleared, and a change to it starts a
// refinement round with the backlog unchanged.
func TestE2EBrief(t *testing.T) {
	h := newHarness(t, 1, false)
	if b, err := LoadBrief(h.ctx, h.r); err != nil || !b.Empty() {
		t.Fatalf("no charter, no brief: %+v, %v", b, err)
	}
	writeFile(t, charterPath(h.repo), "1. Prune dead code.\n")
	b, err := LoadBrief(h.ctx, h.r)
	if err != nil || b.Purpose != "1. Prune dead code." {
		t.Fatalf("migrated: %+v, %v", b, err)
	}
	if n := len(h.beadEvents("", events.BriefMigrated)); n != 1 {
		t.Errorf("%d brief.migrated events, want 1", n)
	}

	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"Bad id","goal":"x","done":""}]}`)); err == nil ||
		!strings.Contains(err.Error(), "/goals/0/id") || !strings.Contains(err.Error(), "/goals/0/done") {
		t.Errorf("a bad brief: %v", err)
	}
	if b, _ := LoadBrief(h.ctx, h.r); b.Purpose != "1. Prune dead code." {
		t.Errorf("a rejected brief was written: %+v", b)
	}

	h.tick() // the round the migrated brief starts
	h.waitRefine()
	rounds := len(h.refineEvents(events.RefineStarted))
	h.tick()
	h.waitRefine()
	if n := len(h.refineEvents(events.RefineStarted)); n != rounds {
		t.Fatalf("%d rounds with nothing changed, want %d", n, rounds)
	}

	out, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"A CLI.","goals":[{"id":"clear-errors","goal":"Errors name what failed.","done":"Every command's errors name the flag or file."}]}`))
	if err != nil || !strings.Contains(out, "Focus goal `clear-errors`") {
		t.Fatalf("save: %q, %v", out, err)
	}
	if n := len(h.beadEvents("", events.BriefUpdated)); n != 1 {
		t.Errorf("%d brief.updated events, want 1", n)
	}
	h.until("a round after the brief changed", 3, func() bool { return len(h.refineEvents(events.RefineStarted)) == rounds+1 })
	h.waitRefine()

	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[]}`)); err != nil {
		t.Fatal(err)
	}
	if b, err := LoadBrief(h.ctx, h.r); err != nil || !b.Empty() {
		t.Errorf("cleared, the charter came back: %+v, %v", b, err)
	}
}

// Code writes the priority a rated bead's severity and goal give it, and
// rewrites it when the lead reorders the brief's goals.
func TestE2ERelevel(t *testing.T) {
	h := newHarness(t, 1, false)
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"export","goal":"g","done":"d"},{"id":"docs","goal":"g","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	id, err := h.bd.Create(h.ctx, "eric", "Export to CSV", "task", "4", "d", nil)
	if err != nil {
		t.Fatal(err)
	}
	unrated, err := h.bd.Create(h.ctx, "eric", "Unrated", "task", "1", "d", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.SeverityNone, pipeline.GoalPrefix + "export"}}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if p := h.show(id).Priority; p != 2 {
		t.Errorf("the focus goal: P%d, want P2", p)
	}
	if p := h.show(unrated).Priority; p != 1 {
		t.Errorf("an unrated bead moved: P%d", p)
	}
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"","goals":[{"id":"docs","goal":"g","done":"d"},{"id":"export","goal":"g","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if p := h.show(id).Priority; p != 3 {
		t.Errorf("another goal: P%d, want P3", p)
	}
	if evs := h.beadEvents(id, events.BeadLeveled); len(evs) != 2 || evs[1].Detail != "P2 → P3" {
		t.Errorf("leveled events: %+v", evs)
	}
}
