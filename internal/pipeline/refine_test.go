package pipeline

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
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
	recent := LastRefine{Started: now.Add(-5 * time.Minute), Ended: now.Add(-4 * time.Minute), Fingerprint: "old"}
	live := LastRefine{Started: now.Add(-10 * time.Minute), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	lost := LastRefine{Started: now.Add(-2 * time.Hour), Ended: now.Add(-3 * time.Hour), Fingerprint: "old"}
	base := RefineNow{Fetched: true, FreeSlot: true, Fingerprint: "new", Last: ended, Now: now, Timeout: 45 * time.Minute}
	// failed is the n-th round in a row that applied nothing, started ago.
	failed := func(n int, ago time.Duration, fp string) LastRefine {
		return LastRefine{Started: now.Add(-ago), Ended: now.Add(-ago + time.Minute), Fingerprint: fp, Fails: n}
	}
	cases := []struct {
		name string
		edit func(*RefineNow)
		want bool
	}{
		{"never ran", func(r *RefineNow) { r.Last = LastRefine{} }, true},
		{"changed", func(*RefineNow) {}, true},
		{"changed just after a round", func(r *RefineNow) { r.Last = recent }, true},
		{"unchanged", func(r *RefineNow) { r.Fingerprint = "old" }, false},
		{"forced, unchanged", func(r *RefineNow) { r.Fingerprint, r.Forced = "old", true }, true},
		{"fetch failed", func(r *RefineNow) { r.Fetched = false }, false},
		{"fetch failed, forced", func(r *RefineNow) { r.Fetched, r.Forced = false, true }, false},
		{"paused", func(r *RefineNow) { r.Paused, r.Forced = true, true }, false},
		{"no free slot", func(r *RefineNow) { r.FreeSlot, r.Forced = false, true }, false},
		{"one is going", func(r *RefineNow) { r.Last, r.Forced = live, true }, false},
		{"the last was lost, not yet ended", func(r *RefineNow) { r.Last = lost }, true},
		{"the last applied nothing, 9 minutes ago", func(r *RefineNow) { r.Last = failed(1, 9*time.Minute, NotApplied) }, false},
		{"the last applied nothing, 10 minutes ago", func(r *RefineNow) { r.Last = failed(1, 10*time.Minute, NotApplied) }, true},
		{"the last was lost, 9 minutes ago", func(r *RefineNow) { r.Last = failed(1, 9*time.Minute, LostRound) }, false},
		{"the second failure, 19 minutes ago", func(r *RefineNow) { r.Last = failed(2, 19*time.Minute, NotApplied) }, false},
		{"the second failure, 20 minutes ago", func(r *RefineNow) { r.Last = failed(2, 20*time.Minute, NotApplied) }, true},
		{"the third failure, 39 minutes ago", func(r *RefineNow) { r.Last = failed(3, 39*time.Minute, NotApplied) }, false},
		{"the third failure, 40 minutes ago", func(r *RefineNow) { r.Last = failed(3, 40*time.Minute, NotApplied) }, true},
		{"the last applied nothing, forced", func(r *RefineNow) { r.Last, r.Forced = failed(3, time.Minute, NotApplied), true }, true},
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

// The queue's room does not decide whether a round is due: a full queue
// still has duplicates to close and beads to rate.
func TestRefineDueWhateverTheRoom(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	queued := beadtype.Bead{ID: "q", Status: "open", Labels: []string{beadtype.StageImplement, Refined}}
	idea := beadtype.Bead{ID: "i", Title: "Idea", Status: "deferred", CreatedBy: ActorRefine}
	edited := idea
	edited.Title = "Sharper idea"
	last := func(all []beadtype.Bead) LastRefine {
		return LastRefine{Started: now.Add(-time.Hour), Ended: now.Add(-time.Hour + time.Minute), Fingerprint: Fingerprint(all, 1, "")}
	}
	for _, c := range []struct {
		name      string
		was, is   []beadtype.Bead
		slots     int
		wantRoom  bool
		wantRound bool
	}{
		{"changed, with no room", []beadtype.Bead{queued, idea}, []beadtype.Bead{queued, edited}, 1, false, true},
		{"unchanged, with room", []beadtype.Bead{idea}, []beadtype.Bead{idea}, 1, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if room := QueueRoom(c.is, c.slots) > 0; room != c.wantRoom {
				t.Fatalf("room %v, want %v", room, c.wantRoom)
			}
			r := RefineNow{Fetched: true, FreeSlot: true, Fingerprint: Fingerprint(c.is, c.slots, ""), Last: last(c.was), Now: now, Timeout: 45 * time.Minute}
			if got := RefineDue(r); got != c.wantRound {
				t.Errorf("due %v, want %v", got, c.wantRound)
			}
		})
	}
}

func TestRefineRetry(t *testing.T) {
	for n, want := range map[int]time.Duration{1: 10 * time.Minute, 2: 20 * time.Minute, 3: 40 * time.Minute, 4: 80 * time.Minute,
		6: 320 * time.Minute, 7: 6 * time.Hour, 100: 6 * time.Hour} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			if got := RefineRetry(n); got != want {
				t.Errorf("RefineRetry(%d) = %v, want %v", n, got, want)
			}
		})
	}
}

// A round ends with the backlog it was briefed on plus its own writes: what
// someone else filed or changed meanwhile makes the next round due, its own
// moves and ideas do not.
func TestRoundFingerprint(t *testing.T) {
	const slots = 2
	b := func(id, title string, labels ...string) beadtype.Bead {
		return beadtype.Bead{ID: id, Title: title, Status: beadtype.StatusOpen, Labels: labels}
	}
	a, dup, lead := b("a", "A"), b("d", "Dup"), b("l", "Lead's")
	dup.CreatedBy = ActorRefine
	before := []beadtype.Bead{a, dup, lead}
	shaped := b("a", "A, shaped", beadtype.Ready, Refined, "size:s")
	idea := beadtype.Bead{ID: "i", Title: "Idea", Status: beadtype.StatusDeferred, CreatedBy: ActorRefine}
	leadEdit := b("l", "Lead's, sharper")
	filed := b("n", "New")
	own := map[string]bool{"a": true, "d": true, "i": true}
	ownAfter := []beadtype.Bead{shaped, lead, idea} // a shaped, d closed, i filed
	for _, c := range []struct {
		name  string
		after []beadtype.Bead
		wrote map[string]bool
		due   bool
	}{
		{"nothing written", before, nil, false},
		{"its own moves and idea", ownAfter, own, false},
		{"a bead edited meanwhile", []beadtype.Bead{shaped, leadEdit, idea}, own, true},
		{"a bead filed meanwhile", append(slices.Clone(ownAfter), filed), own, true},
		{"edited meanwhile, nothing written", []beadtype.Bead{a, dup, leadEdit}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			end := RoundFingerprint(before, c.after, c.wrote, slots, "brief")
			if due := Fingerprint(c.after, slots, "brief") != end; due != c.due {
				t.Errorf("next round due %v, want %v", due, c.due)
			}
		})
	}
}

// Nothing the factory does by itself starts rounds without end: after a
// round, its own moves, code's priority recomputes and the queue room its
// moves took start no second round; and rounds that fail every time back
// off to the cap.
func TestRefineRoundsSettle(t *testing.T) {
	const slots = 2
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	backlog := []beadtype.Bead{
		{ID: "a", Title: "A", Status: beadtype.StatusOpen},
		{ID: "b", Title: "B", Status: beadtype.StatusOpen, Priority: 3},
	}
	tick := 45 * time.Second
	now, rounds := start, 0
	var last LastRefine
	due := func(all []beadtype.Bead) bool {
		return RefineDue(RefineNow{Fetched: true, FreeSlot: true, Fingerprint: Fingerprint(all, slots, ""), Last: last, Now: now, Timeout: 45 * time.Minute})
	}
	if !due(backlog) {
		t.Fatal("the first round is not due")
	}
	// The round makes a ready, rates b and files an idea.
	rounds++
	last = last.Next(events.Event{Event: events.RefineStarted, Run: "r1", Time: now})
	after := []beadtype.Bead{
		{ID: "a", Title: "A", Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready, Refined}},
		{ID: "b", Title: "B", Status: beadtype.StatusOpen, Priority: 3, Labels: []string{SeverityPrefix + "blocker"}},
		{ID: "i", Title: "Idea", Status: beadtype.StatusDeferred, CreatedBy: ActorRefine, Labels: []string{SeverityPrefix + "none"}},
	}
	now = now.Add(5 * time.Minute)
	end := EndFingerprint(true, false, RoundFingerprint(backlog, after, map[string]bool{"a": true, "b": true, "i": true}, slots, ""))
	last = last.Next(events.Event{Event: events.RefineEnded, Run: "r1", Time: now, Detail: end})
	// The ticks after it: code recomputes the priorities, then a joins the
	// queue.
	releveled := slices.Clone(after)
	releveled[1].Priority, releveled[2].Priority = 1, 4
	queuedA := slices.Clone(releveled)
	queuedA[0].Labels = []string{beadtype.StageImplement, Refined}
	for i, all := range [][]beadtype.Bead{after, releveled, queuedA, queuedA} {
		now = now.Add(tick)
		if due(all) {
			rounds++
			t.Errorf("tick %d started round %d", i+1, rounds)
		}
	}

	// Rounds that fail every time: the gaps double to the cap.
	last = LastRefine{}
	now = start
	var starts []time.Time
	for len(starts) < 9 {
		if due(backlog) {
			starts = append(starts, now)
			last = last.Next(events.Event{Event: events.RefineStarted, Run: "r", Time: now})
			last = last.Next(events.Event{Event: events.RefineEnded, Run: "r", Time: now.Add(time.Minute), Detail: NotApplied})
		}
		now = now.Add(tick)
	}
	var gaps []time.Duration
	for i := 1; i < len(starts); i++ {
		gaps = append(gaps, starts[i].Sub(starts[i-1]).Truncate(time.Minute))
	}
	var want []time.Duration
	for _, m := range []int{10, 20, 40, 80, 160, 320, 360, 360} {
		want = append(want, time.Duration(m)*time.Minute)
	}
	if !slices.Equal(gaps, want) {
		t.Errorf("gaps %v, want %v", gaps, want)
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
