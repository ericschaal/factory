package pipeline

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// stateMeta is bead metadata holding s.
func stateMeta(s State) map[string]json.RawMessage {
	s.V = StateVersion
	raw, _ := json.Marshal(s)
	return map[string]json.RawMessage{beadtype.MetaKey: raw}
}

func TestBacklog(t *testing.T) {
	followUp := []beadtype.Dep{{DependsOn: "x-1", Type: "discovered-from"}}
	all := []beadtype.Bead{
		{ID: "f-1", Status: "deferred", Dependencies: followUp},
		{ID: "f-2", Status: "open", Dependencies: followUp, DependentCount: 1}, // something waits on it
		{ID: "f-3", Status: "open", Dependencies: followUp},                    // a parent
		{ID: "c-1", Status: "open", Parent: "f-3"},
		{ID: "i-1", Status: "deferred", CreatedBy: ActorRefine},
		{ID: "h-1", Status: "open"}, // the lead's own
		{ID: "q-1", Status: "open", Labels: []string{beadtype.StageImplement}},
		{ID: "w-1", Status: "in_progress", Assignee: "run-1"},
		{ID: "e-1", Status: "open", Type: "epic"},
		{ID: "n-1", Status: "open", Labels: []string{beadtype.NeedsHuman}},
		{ID: "a-1", Status: "deferred", Assignee: "eric"},
		{ID: "r-1", Status: "open", Labels: []string{beadtype.Ready}},                                                 // waits for the lead's select
		{ID: "r-2", Status: "deferred", Labels: []string{beadtype.Ready}},                                             // the same, deferred
		{ID: "p-1", Status: "open", Labels: []string{beadtype.Replan}},                                                // the planner replans it
		{ID: "s-1", Status: "deferred", Labels: []string{beadtype.StageReview}},                                       // set aside in a stage
		{ID: "k-1", Status: "open", Metadata: stateMeta(State{Planning: []contract.Question{{Ask: "?"}}})},            // asks the lead
		{ID: "k-2", Status: "open", Metadata: stateMeta(State{ReplanFailed: "no plan"})},                              // its planning failed
		{ID: "k-3", Status: "deferred", Labels: []string{beadtype.SetAside}},                                          // the lead parked it
		{ID: "k-4", Status: "open", Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":`)}}, // unreadable
	}
	got, own := map[string]bool{}, map[string]bool{}
	for _, b := range Backlog(all) {
		got[b.ID], own[b.ID] = b.Closable, b.Own
	}
	for id, o := range own {
		if want := id != "c-1" && id != "h-1"; o != want {
			t.Errorf("%s: own=%v, want %v", id, o, want)
		}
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

func TestInFlight(t *testing.T) {
	cases := []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"in a stage", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI}}, true},
		{"selected", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready}}, true},
		{"held by a run", beadtype.Bead{Status: "in_progress", Assignee: "run-1"}, true},
		{"waiting on the lead in a stage", beadtype.Bead{Status: "blocked", Labels: []string{beadtype.StageChanges, beadtype.NeedsHuman}}, true},
		{"backlog", beadtype.Bead{Status: "open"}, false},
		{"deferred backlog", beadtype.Bead{Status: "deferred"}, false},
		{"epic", beadtype.Bead{Status: "open", Type: "epic", Labels: []string{beadtype.StageImplement}}, false},
		{"closed", beadtype.Bead{Status: "closed", Labels: []string{beadtype.StageMerge}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.b.ID, c.b.Title = "x-1", "T"
			got := InFlight([]beadtype.Bead{c.b})
			if c.want != (len(got) == 1) {
				t.Fatalf("got %v, want included=%v", got, c.want)
			}
			if c.want && (got[0].ID != "x-1" || got[0].Title != "T") {
				t.Errorf("got %+v, want id and title", got[0])
			}
			if c.want && len(Backlog([]beadtype.Bead{c.b})) != 0 {
				t.Error("in flight and in the backlog")
			}
		})
	}
}

func TestHashAndFingerprint(t *testing.T) {
	b := beadtype.Bead{ID: "a", Title: "T", Status: "open", Labels: []string{"y", "x"}}
	c := b
	c.Labels = []string{"x", "y"}
	if Hash(&b) != Hash(&c) {
		t.Error("label order changed the hash")
	}
	c.Description = "edited"
	if Hash(&b) == Hash(&c) {
		t.Error("an edit kept the hash")
	}
	one := Fingerprint([]beadtype.Bead{b}, 1)
	if one == Fingerprint([]beadtype.Bead{c}, 1) {
		t.Error("an edit kept the fingerprint")
	}
	queued := b
	queued.ID, queued.Labels = "q", []string{beadtype.StageImplement}
	if Fingerprint([]beadtype.Bead{b, queued}, 1) != one {
		t.Error("a queued bead changed the fingerprint")
	}
	moved := queued
	moved.Labels = []string{beadtype.StageReview}
	if Fingerprint([]beadtype.Bead{b, moved}, 1) != one {
		t.Error("a bead moving through the pipeline changed the fingerprint")
	}
	edited := moved
	edited.Title, edited.Description = "Retitled", "rewritten"
	if Fingerprint([]beadtype.Bead{b, edited}, 1) != one {
		t.Error("an in-flight bead's edit changed the fingerprint")
	}
	refined := queued
	refined.Labels = []string{beadtype.StageReview, Refined}
	inFlight := Fingerprint([]beadtype.Bead{b, refined}, 1)
	if inFlight == one {
		t.Error("a refined bead in flight kept the fingerprint")
	}
	refined.Status = "closed"
	if Fingerprint([]beadtype.Bead{b, refined}, 1) == inFlight {
		t.Error("the refined bead finishing kept the fingerprint")
	}
}

func TestReadySlots(t *testing.T) {
	mk := func(status string, labels ...string) beadtype.Bead {
		return beadtype.Bead{Status: status, Labels: labels}
	}
	refined := mk("open", Refined, beadtype.StageReview)
	lead := mk("open", beadtype.StageImplement)
	cases := []struct {
		name  string
		all   []beadtype.Bead
		slots int
		want  int
	}{
		{"idle: every slot", nil, 3, 3},
		{"idle, one refined going", []beadtype.Bead{refined}, 3, 2},
		{"the lead's work going: one", []beadtype.Bead{lead}, 3, 1},
		{"the lead's work and one refined: none", []beadtype.Bead{lead, refined}, 3, 0},
		{"more refined than the limit", []beadtype.Bead{lead, refined, refined}, 3, 0},
		{"waiting on the lead counts", []beadtype.Bead{mk("blocked", Refined, beadtype.StageChanges, beadtype.NeedsHuman)}, 1, 0},
		{"closed and unstaged beads do not", []beadtype.Bead{mk("closed", Refined, beadtype.StageMerge), mk("open"), mk("deferred", Refined)}, 2, 2},
		{"a cap of 0 still allows one", nil, 0, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ReadySlots(c.all, c.slots); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestPlanSlots(t *testing.T) {
	mk := func(status string, labels ...string) beadtype.Bead {
		return beadtype.Bead{Type: "task", Status: status, Labels: labels}
	}
	asks := mk("open", RefineSent)
	asks.Metadata = stateMeta(State{Planning: []contract.Question{{Ask: "which?"}}})
	cases := []struct {
		name  string
		all   []beadtype.Bead
		slots int
		want  int
	}{
		{"idle: every slot", nil, 3, 3},
		{"work going: one", []beadtype.Bead{mk("open", beadtype.StageImplement)}, 3, 1},
		{"one with the planner", []beadtype.Bead{mk("deferred", RefineSent, beadtype.Replan)}, 3, 2},
		{"one asking the lead", []beadtype.Bead{asks}, 1, 0},
		{"ready, not selected: still counts", []beadtype.Bead{mk("open", RefineSent, beadtype.Ready)}, 1, 0},
		{"selected: free again", []beadtype.Bead{mk("open", RefineSent, beadtype.StageImplement)}, 1, 1},
		{"taken back by the lead: free again", []beadtype.Bead{mk("open", RefineSent, beadtype.SetAside)}, 1, 1},
		{"parked by the lead: free again", []beadtype.Bead{mk("deferred", RefineSent, beadtype.SetAside)}, 1, 1},
		{"closed: free again", []beadtype.Bead{mk("closed", RefineSent, beadtype.Replan)}, 1, 1},
		{"a cap of 0 still allows one", nil, 0, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := PlanSlots(c.all, c.slots); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestFingerprintFollowsReadySlots(t *testing.T) {
	lead := beadtype.Bead{ID: "l", Status: "open", Labels: []string{beadtype.StageReview}}
	if Fingerprint([]beadtype.Bead{lead}, 3) == Fingerprint(nil, 3) {
		t.Error("the lead's work finishing kept the fingerprint")
	}
	if Fingerprint(nil, 3) == Fingerprint(nil, 1) {
		t.Error("a new cap kept the fingerprint")
	}
}

func TestRefineDue(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ended := LastRefine{Started: now.Add(-2 * time.Hour), Ended: now.Add(-2*time.Hour + time.Minute), Fingerprint: "old"}
	recent := LastRefine{Started: now.Add(-30 * time.Minute), Ended: now.Add(-29 * time.Minute), Fingerprint: "old"}
	live := LastRefine{Started: now.Add(-10 * time.Minute), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	lost := LastRefine{Started: now.Add(-2 * time.Hour), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	base := RefineNow{Charter: true, Fetched: true, FreeSlot: true, Fingerprint: "new", Last: ended, Now: now, Timeout: 45 * time.Minute}
	failed := func(l LastRefine) LastRefine { l.Fingerprint = NotApplied; return l }
	cases := []struct {
		name string
		edit func(*RefineNow)
		want bool
	}{
		{"backlog changed", func(*RefineNow) {}, true},
		{"never ran", func(r *RefineNow) { r.Last = LastRefine{} }, true},
		{"unchanged", func(r *RefineNow) { r.Fingerprint = "old" }, false},
		{"within the hour", func(r *RefineNow) { r.Last = recent }, false},
		{"within the hour, with a slot to fill", func(r *RefineNow) { r.Last, r.ReadySlots = recent, 1 }, true},
		{"slot to fill, unchanged", func(r *RefineNow) { r.ReadySlots, r.Fingerprint = 1, "old" }, false},
		{"forced within the hour", func(r *RefineNow) { r.Last, r.Forced = recent, true }, true},
		{"forced, unchanged", func(r *RefineNow) { r.Fingerprint, r.Forced = "old", true }, true},
		{"no charter", func(r *RefineNow) { r.Charter, r.Forced = false, true }, false},
		{"fetch failed", func(r *RefineNow) { r.Fetched, r.ReadySlots = false, 1 }, false},
		{"fetch failed, forced", func(r *RefineNow) { r.Fetched, r.Forced = false, true }, false},
		{"paused", func(r *RefineNow) { r.Paused, r.Forced = true, true }, false},
		{"no free slot", func(r *RefineNow) { r.FreeSlot, r.Forced = false, true }, false},
		{"one is going", func(r *RefineNow) { r.Last, r.Forced = live, true }, false},
		{"the last was lost", func(r *RefineNow) { r.Last = lost }, true},
		{"the last applied nothing, within the hour, with a slot to fill", func(r *RefineNow) {
			r.Last, r.ReadySlots = failed(recent), 1
		}, false},
		{"the last applied nothing, an hour ago", func(r *RefineNow) { r.Last = failed(ended) }, true},
		{"the last applied nothing, forced", func(r *RefineNow) { r.Last, r.Forced = failed(recent), true }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := base
			c.edit(&r)
			if got := RefineDue(r); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
