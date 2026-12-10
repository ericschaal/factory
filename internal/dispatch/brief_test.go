package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"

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

// A goal whose work has all closed for a week is asked about: Not yet asks
// again a week later, and Done removes it from the stored brief, the focus
// still first. A goal that never had a bead is not asked about.
func TestE2EIdleGoal(t *testing.T) {
	h := newHarness(t, 1, false)
	if _, err := SaveBrief(h.ctx, h.r, []byte(`{"purpose":"p","goals":[{"id":"export","goal":"Export to CSV.","done":"d"},{"id":"docs","goal":"g","done":"d"},{"id":"never","goal":"g","done":"d"}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, goal := range []string{"export", "docs"} {
		id, err := h.bd.Create(h.ctx, "eric", "Work on "+goal, "task", "2", "d", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.SeverityNone, pipeline.GoalPrefix + goal}}); err != nil {
			t.Fatal(err)
		}
		if err := h.bd.Close(h.ctx, id, "eric", "done"); err != nil {
			t.Fatal(err)
		}
	}
	idle := func(now time.Time) []string {
		t.Helper()
		gs, err := IdleGoals(h.ctx, h.r, now)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, g := range gs {
			ids = append(ids, g.ID)
		}
		return ids
	}
	now := time.Now()
	if got := idle(now); len(got) != 0 {
		t.Errorf("idle the day its work closed: %v", got)
	}
	if _, err := GoalDone(h.ctx, h.r, "export", now); err == nil {
		t.Error("Done on a goal not asked about went through")
	}
	week := now.Add(pipeline.GoalIdleFor + time.Hour)
	if got := idle(week); !slices.Equal(got, []string{"export", "docs"}) {
		t.Fatalf("idle a week later: %v, want [export docs]", got)
	}
	if out := Status(h.ctx, h.global, h.d.Control, h.d.Repos, week); !strings.Contains(out, "factory goal done export") {
		t.Errorf("status does not ask about the goal:\n%s", out)
	}

	if _, err := GoalNotYet(h.ctx, h.r, "docs", week); err != nil {
		t.Fatal(err)
	}
	if got := idle(week.Add(pipeline.GoalIdleFor - time.Hour)); !slices.Equal(got, []string{"export"}) {
		t.Errorf("idle within a week of Not yet: %v, want [export]", got)
	}
	if got := idle(week.Add(pipeline.GoalIdleFor)); !slices.Equal(got, []string{"export", "docs"}) {
		t.Errorf("idle a week after Not yet: %v, want [export docs]", got)
	}

	if _, err := GoalDone(h.ctx, h.r, "export", week); err != nil {
		t.Fatal(err)
	}
	b, err := LoadBrief(h.ctx, h.r)
	if err != nil || !slices.Equal(b.GoalIDs(), []string{"docs", "never"}) || b.Purpose != "p" {
		t.Errorf("the stored brief after Done: %+v, %v; want goals [docs never]", b, err)
	}
	if got := idle(week); len(got) != 0 {
		t.Errorf("idle after Done and Not yet: %v", got)
	}
}
