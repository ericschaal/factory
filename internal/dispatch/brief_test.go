package dispatch

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/events"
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
