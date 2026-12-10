package pipeline

import (
	"encoding/json"
	"strings"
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
		{ID: "t-1", Status: "open", CreatedBy: ActorRetro, Labels: []string{RetroLabel}}, // a retro finding
		{ID: "u-1", Status: "open", CreatedBy: ActorAudit, Labels: []string{AuditLabel}}, // an audit proposal
		{ID: "h-1", Status: "open"},                                                      // the lead's own
		{ID: "q-1", Status: "open", Labels: []string{beadtype.StageImplement}},
		{ID: "w-1", Status: "in_progress", Assignee: "run-1"},
		{ID: "e-1", Status: "open", Type: "epic"},
		{ID: "n-1", Status: "open", Labels: []string{beadtype.NeedsHuman}},
		{ID: "a-1", Status: "deferred", Assignee: "eric"},
		{ID: "r-1", Status: "open", Labels: []string{beadtype.Ready}},                                                 // the planner made it ready: refinement shapes it
		{ID: "r-2", Status: "deferred", Labels: []string{beadtype.Ready}},                                             // the same, deferred
		{ID: "r-3", Status: "open", Labels: []string{beadtype.Ready, Refined}},                                        // shaped already
		{ID: "r-4", Status: "open", Labels: []string{beadtype.Ready, beadtype.SetAside}},                              // the lead set it aside
		{ID: "p-1", Status: "open", Labels: []string{beadtype.Replan}},                                                // the planner replans it
		{ID: "s-1", Status: "deferred", Labels: []string{beadtype.StageReview}},                                       // set aside in a stage
		{ID: "k-1", Status: "open", Metadata: stateMeta(State{Planning: []contract.Question{{Ask: "?"}}})},            // asks the lead
		{ID: "k-2", Status: "open", Metadata: stateMeta(State{ReplanFailed: "no plan"})},                              // its planning failed
		{ID: "k-3", Status: "deferred", Labels: []string{beadtype.SetAside}},                                          // the lead said not now
		{ID: "k-4", Status: "open", Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":`)}}, // unreadable
	}
	got, own := map[string]bool{}, map[string]bool{}
	for _, b := range Backlog(all) {
		got[b.ID], own[b.ID] = b.Closable, b.Own
	}
	for id, o := range own {
		if want := id != "c-1" && id != "h-1" && id != "r-1" && id != "r-2"; o != want {
			t.Errorf("%s: own=%v, want %v", id, o, want)
		}
	}
	want := map[string]bool{"f-1": true, "f-2": false, "f-3": false, "c-1": false, "i-1": true, "t-1": true, "u-1": true, "h-1": false, "r-1": false, "r-2": false}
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
		{"shaped", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready, Refined}}, true},
		{"ready, not shaped", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready}}, false},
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

func TestKnownBroken(t *testing.T) {
	cases := []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"broken", beadtype.Bead{ID: "x-1", Status: "open", Labels: []string{SeverityBroken}}, true},
		{"blocker in a stage", beadtype.Bead{ID: "x-1", Status: "in_progress", Labels: []string{SeverityBlocker, beadtype.StageImplement}}, true},
		{"deferred broken", beadtype.Bead{ID: "x-1", Status: "deferred", Labels: []string{SeverityBroken}}, true},
		{"workaround", beadtype.Bead{ID: "x-1", Status: "open", Labels: []string{SeverityWorkaround}}, false},
		{"not rated", beadtype.Bead{ID: "x-1", Status: "open"}, false},
		{"closed broken", beadtype.Bead{ID: "x-1", Status: "closed", Labels: []string{SeverityBroken}}, false},
		{"broken epic", beadtype.Bead{ID: "x-1", Status: "open", Type: "epic", Labels: []string{SeverityBroken}}, false},
		{"the bead itself", beadtype.Bead{ID: "self", Status: "open", Labels: []string{SeverityBroken}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.b.Title = "T"
			got := KnownBroken([]beadtype.Bead{c.b}, "self")
			if c.want != (len(got) == 1) {
				t.Fatalf("got %v, want included=%v", got, c.want)
			}
			if c.want && (got[0].ID != "x-1" || got[0].Title != "T" || got[0].Severity == "") {
				t.Errorf("got %+v, want id, title and severity", got[0])
			}
		})
	}
	t.Run("worst first", func(t *testing.T) {
		got := KnownBroken([]beadtype.Bead{
			{ID: "a", Status: "open", Labels: []string{SeverityBlocker}},
			{ID: "b", Status: "open", Labels: []string{SeverityBroken}},
			{ID: "c", Status: "open", Labels: []string{SeverityBlocker}},
		}, "")
		var ids []string
		for _, k := range got {
			ids = append(ids, k.ID)
		}
		if strings.Join(ids, ",") != "b,a,c" {
			t.Errorf("got %v, want b,a,c", ids)
		}
	})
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
	one := Fingerprint([]beadtype.Bead{b}, 1, "")
	if one == Fingerprint([]beadtype.Bead{c}, 1, "") {
		t.Error("an edit kept the fingerprint")
	}
	moved := b
	moved.ID, moved.Labels, moved.Assignee = "q", []string{beadtype.StageImplement}, "run"
	inFlight := Fingerprint([]beadtype.Bead{b, moved}, 1, "")
	if inFlight != one {
		t.Error("a bead in flight changed the fingerprint")
	}
	moved.Labels, moved.Assignee = []string{beadtype.StageReview}, ""
	if Fingerprint([]beadtype.Bead{b, moved}, 1, "") != inFlight {
		t.Error("a bead moving through the pipeline changed the fingerprint")
	}
	moved.Title, moved.Description = "Retitled", "rewritten"
	if Fingerprint([]beadtype.Bead{b, moved}, 1, "") != inFlight {
		t.Error("an in-flight bead's edit changed the fingerprint")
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
		{"ready, not queued: still counts", []beadtype.Bead{mk("open", RefineSent, beadtype.Ready)}, 1, 0},
		{"queued: free again", []beadtype.Bead{mk("open", RefineSent, beadtype.StageImplement)}, 1, 1},
		{"taken back by the lead: free again", []beadtype.Bead{mk("open", RefineSent, beadtype.SetAside)}, 1, 1},
		{"set for later by the lead: free again", []beadtype.Bead{mk("deferred", RefineSent, beadtype.SetAside)}, 1, 1},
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

// The fingerprint changes when a queued bead starts, and not when a shaped
// bead joins the queue.
func TestFingerprintFollowsQueueRoom(t *testing.T) {
	shaped := beadtype.Bead{ID: "s", Status: "open", Labels: []string{beadtype.Ready, Refined}}
	queued := beadtype.Bead{ID: "s", Status: "open", Labels: []string{beadtype.StageImplement, Refined}}
	started := queued
	started.Assignee = "run"
	if Fingerprint([]beadtype.Bead{shaped}, 3, "") != Fingerprint([]beadtype.Bead{queued}, 3, "") {
		t.Error("joining the queue changed the fingerprint")
	}
	if Fingerprint([]beadtype.Bead{queued}, 3, "") == Fingerprint([]beadtype.Bead{started}, 3, "") {
		t.Error("a start kept the fingerprint")
	}
	if Fingerprint(nil, 3, "") == Fingerprint(nil, 1, "") {
		t.Error("a new cap kept the fingerprint")
	}
	if Fingerprint([]beadtype.Bead{shaped}, 3, "") == Fingerprint([]beadtype.Bead{shaped}, 3, `{"purpose":"x"}`) {
		t.Error("a new product brief kept the fingerprint")
	}
}

func TestRefineDue(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ended := LastRefine{Started: now.Add(-2 * time.Hour), Ended: now.Add(-2*time.Hour + time.Minute), Fingerprint: "old"}
	recent := LastRefine{Started: now.Add(-30 * time.Minute), Ended: now.Add(-29 * time.Minute), Fingerprint: "old"}
	retry := LastRefine{Started: now.Add(-time.Hour), Ended: now.Add(-time.Hour + time.Minute), Fingerprint: NotApplied}
	live := LastRefine{Started: now.Add(-10 * time.Minute), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	lost := LastRefine{Started: now.Add(-2 * time.Hour), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	base := RefineNow{Fetched: true, FreeSlot: true, Room: 1, Fingerprint: "new", Last: ended, Now: now, Timeout: 45 * time.Minute}
	failed := func(l LastRefine) LastRefine { l.Fingerprint = NotApplied; return l }
	cases := []struct {
		name string
		edit func(*RefineNow)
		want bool
	}{
		{"backlog changed with no room after an hour", func(r *RefineNow) { r.Room = 0 }, false},
		{"never ran", func(r *RefineNow) { r.Last = LastRefine{} }, true},
		{"unchanged", func(r *RefineNow) { r.Fingerprint = "old" }, false},
		{"backlog changed with no room after a recent round", func(r *RefineNow) { r.Last, r.Room = recent, 0 }, false},
		{"backlog changed with room", func(r *RefineNow) { r.Last = recent }, true},
		{"slot to fill, unchanged", func(r *RefineNow) { r.Room, r.Fingerprint = 1, "old" }, false},
		{"forced with no room", func(r *RefineNow) { r.Room, r.Forced = 0, true }, true},
		{"forced, unchanged", func(r *RefineNow) { r.Fingerprint, r.Forced = "old", true }, true},
		{"fetch failed", func(r *RefineNow) { r.Fetched, r.Room = false, 1 }, false},
		{"fetch failed, forced", func(r *RefineNow) { r.Fetched, r.Forced = false, true }, false},
		{"paused", func(r *RefineNow) { r.Paused, r.Forced = true, true }, false},
		{"no free slot", func(r *RefineNow) { r.FreeSlot, r.Forced = false, true }, false},
		{"one is going", func(r *RefineNow) { r.Last, r.Forced = live, true }, false},
		{"the last was lost", func(r *RefineNow) { r.Last = lost }, true},
		{"the last applied nothing, within the hour, with a slot to fill", func(r *RefineNow) {
			r.Last, r.Room = failed(recent), 1
		}, false},
		{"the last applied nothing, an hour ago, with room", func(r *RefineNow) { r.Last = retry }, true},
		{"the last applied nothing, an hour ago, with no room", func(r *RefineNow) { r.Last, r.Room = retry, 0 }, false},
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

func TestEndFingerprint(t *testing.T) {
	for _, tt := range []struct {
		name              string
		applied, outdated bool
		want              string
	}{
		{"applied", true, false, "now"},
		{"applied, a move skipped on a changed bead", true, true, Outdated},
		{"applied nothing", false, false, NotApplied},
		{"applied nothing, outdated", false, true, NotApplied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := EndFingerprint(tt.applied, tt.outdated, "now"); got != tt.want {
				t.Errorf("EndFingerprint = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRequestedMeanwhile(t *testing.T) {
	bead := func(labels ...string) beadtype.Bead {
		return beadtype.Bead{ID: "a", Title: "A", Status: beadtype.StatusOpen, Labels: append([]string{beadtype.Ready}, labels...)}
	}
	plain, requested := bead(), bead(QueueRequest)
	other := requested
	other.ID = "b"
	for _, c := range []struct {
		name          string
		before, after []beadtype.Bead
		wrote         map[string]bool
		want          bool
	}{
		{"nothing changed", []beadtype.Bead{plain}, []beadtype.Bead{plain}, nil, false},
		{"a request the brief showed", []beadtype.Bead{requested}, []beadtype.Bead{requested}, nil, false},
		{"queued during the round", []beadtype.Bead{plain}, []beadtype.Bead{requested}, nil, true},
		{"filed and queued during the round", nil, []beadtype.Bead{other}, nil, true},
		{"queued during the round, and the round rated it", []beadtype.Bead{plain}, []beadtype.Bead{requested}, map[string]bool{"a": true}, true},
		{"a request the brief showed, the round's own move on it", []beadtype.Bead{requested}, []beadtype.Bead{bead(QueueRequest, "size:s")}, map[string]bool{"a": true}, false},
		{"a request the brief showed, edited meanwhile", []beadtype.Bead{requested}, []beadtype.Bead{bead(QueueRequest, "size:s")}, nil, true},
		{"queued, and shaped by the round", []beadtype.Bead{plain}, []beadtype.Bead{bead(QueueRequest, Refined)}, map[string]bool{"a": true}, false},
		{"another edit, no request", []beadtype.Bead{plain}, []beadtype.Bead{bead("size:s")}, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := RequestedMeanwhile(c.before, c.after, c.wrote); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestReshapedMeanwhile(t *testing.T) {
	bead := func(labels ...string) beadtype.Bead {
		return beadtype.Bead{ID: "a", Title: "A", Status: beadtype.StatusOpen, Labels: append([]string{beadtype.Ready}, labels...)}
	}
	shaped, unshaped := bead(Refined), bead()
	queued := bead(Refined, beadtype.StageImplement)
	for _, c := range []struct {
		name          string
		before, after []beadtype.Bead
		wrote         map[string]bool
		want          bool
	}{
		{"still shaped", []beadtype.Bead{shaped}, []beadtype.Bead{shaped}, nil, false},
		{"groomed back to Shaping during the round", []beadtype.Bead{shaped}, []beadtype.Bead{unshaped}, nil, true},
		{"unshaped in the brief already", []beadtype.Bead{unshaped}, []beadtype.Bead{unshaped}, nil, false},
		{"shaped, then queued", []beadtype.Bead{shaped}, []beadtype.Bead{queued}, nil, false},
		{"back to Shaping, and the round wrote it", []beadtype.Bead{shaped}, []beadtype.Bead{unshaped}, map[string]bool{"a": true}, false},
		{"filed during the round", nil, []beadtype.Bead{unshaped}, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ReshapedMeanwhile(c.before, c.after, c.wrote); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
