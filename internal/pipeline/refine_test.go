package pipeline

import (
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
)

func TestBacklog(t *testing.T) {
	followUp := []beads.Dep{{DependsOn: "x-1", Type: "discovered-from"}}
	all := []beads.Bead{
		{ID: "f-1", Status: "deferred", Dependencies: followUp},
		{ID: "f-2", Status: "open", Dependencies: followUp, DependentCount: 1}, // something waits on it
		{ID: "f-3", Status: "open", Dependencies: followUp},                    // a parent
		{ID: "c-1", Status: "open", Parent: "f-3"},
		{ID: "i-1", Status: "deferred", CreatedBy: ActorRefine},
		{ID: "h-1", Status: "open"}, // the lead's own
		{ID: "q-1", Status: "open", Labels: []string{beads.StageImplement}},
		{ID: "w-1", Status: "in_progress", Assignee: "run-1"},
		{ID: "e-1", Status: "open", Type: "epic"},
		{ID: "n-1", Status: "open", Labels: []string{beads.NeedsHuman}},
		{ID: "a-1", Status: "deferred", Assignee: "eric"},
	}
	got := map[string]bool{}
	for _, b := range Backlog(all) {
		got[b.ID] = b.Closable
	}
	want := map[string]bool{"f-1": true, "f-2": false, "f-3": false, "c-1": false, "i-1": true, "h-1": false}
	if len(got) != len(want) {
		t.Fatalf("backlog %v, want %v", got, want)
	}
	for id, c := range want {
		if g, ok := got[id]; !ok || g != c {
			t.Errorf("%s: in=%v closable=%v, want closable=%v", id, ok, g, c)
		}
	}
}

func TestHashAndFingerprint(t *testing.T) {
	b := beads.Bead{ID: "a", Title: "T", Status: "open", Labels: []string{"y", "x"}}
	c := b
	c.Labels = []string{"x", "y"}
	if Hash(&b) != Hash(&c) {
		t.Error("label order changed the hash")
	}
	c.Description = "edited"
	if Hash(&b) == Hash(&c) {
		t.Error("an edit kept the hash")
	}
	one := Fingerprint([]beads.Bead{b})
	if one == Fingerprint([]beads.Bead{c}) {
		t.Error("an edit kept the fingerprint")
	}
	queued := b
	queued.ID, queued.Labels = "q", []string{beads.StageImplement}
	if Fingerprint([]beads.Bead{b, queued}) != one {
		t.Error("a queued bead changed the fingerprint")
	}
	moved := queued
	moved.Labels = []string{beads.StageReview}
	if Fingerprint([]beads.Bead{b, moved}) != one {
		t.Error("a bead moving through the pipeline changed the fingerprint")
	}
	refined := queued
	refined.Labels = []string{beads.StageReview, Refined}
	inFlight := Fingerprint([]beads.Bead{b, refined})
	if inFlight == one {
		t.Error("a refined bead in flight kept the fingerprint")
	}
	refined.Status = "closed"
	if Fingerprint([]beads.Bead{b, refined}) == inFlight {
		t.Error("the refined bead finishing kept the fingerprint")
	}
}

func TestRefinedInFlight(t *testing.T) {
	cases := []struct {
		b    beads.Bead
		want bool
	}{
		{beads.Bead{Status: "open", Labels: []string{Refined, beads.StageReview}}, true},
		{beads.Bead{Status: "blocked", Labels: []string{Refined, beads.StageChanges, beads.NeedsHuman}}, true},
		{beads.Bead{Status: "closed", Labels: []string{Refined, beads.StageMerge}}, false},
		{beads.Bead{Status: "deferred", Labels: []string{Refined}}, false}, // put back by the lead
		{beads.Bead{Status: "open", Labels: []string{beads.StageReview}}, false},
	}
	for i, c := range cases {
		if got := RefinedInFlight([]beads.Bead{c.b}); got != c.want {
			t.Errorf("%d: got %v", i, got)
		}
	}
}

func TestRefineDue(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ended := LastRefine{Started: now.Add(-2 * time.Hour), Ended: now.Add(-2*time.Hour + time.Minute), Fingerprint: "old"}
	recent := LastRefine{Started: now.Add(-30 * time.Minute), Ended: now.Add(-29 * time.Minute), Fingerprint: "old"}
	live := LastRefine{Started: now.Add(-10 * time.Minute), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	lost := LastRefine{Started: now.Add(-2 * time.Hour), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	base := RefineNow{Charter: true, FreeSlot: true, Fingerprint: "new", Last: ended, Now: now, Timeout: 45 * time.Minute}
	cases := []struct {
		name string
		edit func(*RefineNow)
		want bool
	}{
		{"backlog changed", func(*RefineNow) {}, true},
		{"never ran", func(r *RefineNow) { r.Last = LastRefine{} }, true},
		{"unchanged", func(r *RefineNow) { r.Fingerprint = "old" }, false},
		{"within the hour", func(r *RefineNow) { r.Last = recent }, false},
		{"forced within the hour", func(r *RefineNow) { r.Last, r.Forced = recent, true }, true},
		{"forced, unchanged", func(r *RefineNow) { r.Fingerprint, r.Forced = "old", true }, true},
		{"no charter", func(r *RefineNow) { r.Charter, r.Forced = false, true }, false},
		{"paused", func(r *RefineNow) { r.Paused, r.Forced = true, true }, false},
		{"no free slot", func(r *RefineNow) { r.FreeSlot, r.Forced = false, true }, false},
		{"one is going", func(r *RefineNow) { r.Last, r.Forced = live, true }, false},
		{"the last was lost", func(r *RefineNow) { r.Last = lost }, true},
	}
	for _, c := range cases {
		r := base
		c.edit(&r)
		if got := RefineDue(r); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
