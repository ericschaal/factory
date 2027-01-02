package pipeline

import (
	"encoding/json"
	"fmt"
	"reflect"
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

func TestTouchable(t *testing.T) {
	failed := stateMeta(State{ReplanFailed: "no plan"})
	for _, tc := range []struct {
		name string
		bead beadtype.Bead
		want bool
	}{
		{name: "open", bead: beadtype.Bead{Status: beadtype.StatusOpen}, want: true},
		{name: "later", bead: beadtype.Bead{Status: beadtype.StatusDeferred}, want: true},
		{name: "made-ready-by-the-planner", bead: beadtype.Bead{Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready}}, want: true},
		{name: "shaped", bead: beadtype.Bead{Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready, Refined}}},
		{name: "replan-failed", bead: beadtype.Bead{Status: beadtype.StatusOpen, Metadata: failed}},
		{name: "replan-failed-in-later", bead: beadtype.Bead{Status: beadtype.StatusDeferred, Metadata: failed}},
		{name: "replan-failed-on-a-ready-bead", bead: beadtype.Bead{Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready}, Metadata: failed}},
		{name: "replan-failed-on-a-ready-bead-in-later", bead: beadtype.Bead{Status: beadtype.StatusDeferred, Labels: []string{beadtype.Ready}, Metadata: failed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := touchable(&tc.bead); got != tc.want {
				t.Errorf("touchable = %v, want %v", got, tc.want)
			}
		})
	}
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

func TestRefinePrerequisiteFirst(t *testing.T) {
	t.Parallel()
	first := beadtype.Bead{
		ID: "qr", Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready, "risk:security"},
		Design: "Prerequisite: settings merged first.",
	}
	q := QueuePolicy{Slots: 1}
	for _, tc := range []struct {
		name   string
		labels []string
	}{
		{name: "both planned"},
		{name: "dependent awaiting approval", labels: []string{Refined}},
		{name: "dependent approved", labels: []string{Refined, "approved:security"}},
		{name: "dependent queued", labels: []string{Refined, beadtype.StageImplement}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := beadtype.Bead{
				ID: "settings", Title: "API settings", Status: beadtype.StatusOpen,
				Labels:       slices.Concat(first.Labels, tc.labels),
				Dependencies: []beadtype.Dep{{Type: "blocks", DependsOn: first.ID}},
			}
			all := []beadtype.Bead{next, first}
			in := contract.RefineInput{
				Backlog: Backlog(all), InFlight: InFlight(all),
				Ready: QueueRoom(all, q), Approval: ApprovalRoom(all, q.Slots),
			}
			if len(in.Backlog) != 1 || in.Backlog[0].ID != first.ID || in.Approval != 1 || in.Ready != 1 {
				t.Fatalf("want room for the prerequisite only, got:\n%s", in.Brief())
			}
			if brief := in.Brief(); !strings.Contains(brief, "settings — API settings waits on qr") ||
				strings.Contains(brief, "Queued or being built") {
				t.Errorf("missing dependency order or misreported active work:\n%s", brief)
			}
			move := contract.Move{ID: first.ID, Action: "ready", Spec: &contract.Respec{
				Title: "QR only", Criteria: []string{"QR works"}, Design: "Out of scope: API settings",
				Risks: contract.Risks{"security"},
			}}
			if err := (contract.Refine{Moves: []contract.Move{move}}).Check(in); err != nil {
				t.Fatalf("prerequisite refused: %v", err)
			}
			move.ID = next.ID
			if err := (contract.Refine{Moves: []contract.Move{move}}).Check(in); err == nil {
				t.Error("accepted a ready move on the dependent")
			}
			if Fingerprint(all, q, "") == Fingerprint([]beadtype.Bead{first}, q, "") {
				t.Error("a waiting dependent did not wake refinement")
			}
		})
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

func TestRefineWaitingOn(t *testing.T) {
	t.Parallel()
	next := beadtype.Bead{
		ID: "next", Parent: "epic", Status: beadtype.StatusOpen,
		Dependencies: []beadtype.Dep{
			{Type: "blocks", DependsOn: "b"}, {Type: "blocks", DependsOn: "a"}, {Type: "blocks", DependsOn: "a"},
			{Type: "blocks", DependsOn: "epic"}, {Type: "blocks", DependsOn: "next"}, {Type: "blocks", DependsOn: "done"},
			{Type: "discovered-from", DependsOn: "source"},
		},
	}
	all := []beadtype.Bead{
		next, {ID: "a", Status: beadtype.StatusOpen}, {ID: "b", Status: beadtype.StatusDeferred},
		{ID: "epic", Type: "epic"}, {ID: "done", Status: beadtype.StatusClosed}, {ID: "source", Status: beadtype.StatusOpen},
	}
	if got := InFlight(all); len(got) != 1 || !slices.Equal(got[0].WaitsOn, []string{"a", "b"}) {
		t.Fatalf("want two open prerequisites in stable order, got %+v", got)
	}
	all[0].Status, all[0].Assignee = beadtype.StatusInProgress, "run"
	if got := InFlight(all); len(got) != 1 || len(got[0].WaitsOn) != 0 {
		t.Fatalf("a running bead must remain active, got %+v", got)
	}
}

func TestKnownBroken(t *testing.T) {
	cases := []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"urgent", beadtype.Bead{ID: "x-1", Status: "open", Labels: []string{UrgentYes}}, true},
		{"urgent in a stage", beadtype.Bead{ID: "x-1", Status: "in_progress", Labels: []string{UrgentYes, beadtype.StageImplement}}, true},
		{"deferred urgent", beadtype.Bead{ID: "x-1", Status: "deferred", Labels: []string{UrgentYes}}, true},
		{"not urgent", beadtype.Bead{ID: "x-1", Status: "open", Labels: []string{UrgentNo}}, false},
		{"a bug not urgent", beadtype.Bead{ID: "x-1", Status: "open", Type: "bug", Labels: []string{UrgentNo}}, false},
		{"not rated", beadtype.Bead{ID: "x-1", Status: "open"}, false},
		{"closed urgent", beadtype.Bead{ID: "x-1", Status: "closed", Labels: []string{UrgentYes}}, false},
		{"urgent epic", beadtype.Bead{ID: "x-1", Status: "open", Type: "epic", Labels: []string{UrgentYes}}, false},
		{"the bead itself", beadtype.Bead{ID: "self", Status: "open", Labels: []string{UrgentYes}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.b.Title = "T"
			got := KnownBroken([]beadtype.Bead{c.b}, "self")
			if c.want != (len(got) == 1) {
				t.Fatalf("got %v, want included=%v", got, c.want)
			}
			if c.want && (got[0].ID != "x-1" || got[0].Title != "T" || got[0].Urgent != "yes") {
				t.Errorf("got %+v, want id, title and urgent yes", got[0])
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
	one := Fingerprint([]beadtype.Bead{b}, QueuePolicy{Slots: 1}, "")
	if one == Fingerprint([]beadtype.Bead{c}, QueuePolicy{Slots: 1}, "") {
		t.Error("an edit kept the fingerprint")
	}
	moved := b
	moved.ID, moved.Labels, moved.Assignee = "q", []string{beadtype.StageImplement}, "run"
	inFlight := Fingerprint([]beadtype.Bead{b, moved}, QueuePolicy{Slots: 1}, "")
	if inFlight != one {
		t.Error("a bead in flight changed the fingerprint")
	}
	moved.Labels, moved.Assignee = []string{beadtype.StageReview}, ""
	if Fingerprint([]beadtype.Bead{b, moved}, QueuePolicy{Slots: 1}, "") != inFlight {
		t.Error("a bead moving through the pipeline changed the fingerprint")
	}
	moved.Title, moved.Description = "Retitled", "rewritten"
	if Fingerprint([]beadtype.Bead{b, moved}, QueuePolicy{Slots: 1}, "") != inFlight {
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
	if Fingerprint([]beadtype.Bead{shaped}, QueuePolicy{Slots: 3}, "") != Fingerprint([]beadtype.Bead{queued}, QueuePolicy{Slots: 3}, "") {
		t.Error("joining the queue changed the fingerprint")
	}
	if Fingerprint([]beadtype.Bead{queued}, QueuePolicy{Slots: 3}, "") == Fingerprint([]beadtype.Bead{started}, QueuePolicy{Slots: 3}, "") {
		t.Error("a start kept the fingerprint")
	}
	if Fingerprint(nil, QueuePolicy{Slots: 3}, "") == Fingerprint(nil, QueuePolicy{Slots: 1}, "") {
		t.Error("a new cap kept the fingerprint")
	}
	if Fingerprint([]beadtype.Bead{shaped}, QueuePolicy{Slots: 3}, "") == Fingerprint([]beadtype.Bead{shaped}, QueuePolicy{Slots: 3}, `{"purpose":"x"}`) {
		t.Error("a new product brief kept the fingerprint")
	}
}

func TestFingerprintFollowsApprovalRoom(t *testing.T) {
	queued := beadtype.Bead{ID: "q", Status: "open", Labels: []string{beadtype.StageImplement}}
	waiting := beadtype.Bead{ID: "r", Status: "open", Labels: []string{beadtype.Ready, Refined, "risk:security"}}
	if Fingerprint([]beadtype.Bead{queued}, QueuePolicy{Slots: 1}, "") == Fingerprint([]beadtype.Bead{queued, waiting}, QueuePolicy{Slots: 1}, "") {
		t.Error("filling the approval list while the queue was full kept the fingerprint")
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
		{"a planning round holds the repo", func(r *RefineNow) { r.Planning = true }, false},
		{"a planning round holds the repo, forced", func(r *RefineNow) { r.Planning, r.Forced = true, true }, false},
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
			if r.Planning && r.Possible() {
				t.Errorf("Possible = true while a planning round holds the repo")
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
		return LastRefine{Started: now.Add(-time.Hour), Ended: now.Add(-time.Hour + time.Minute), Fingerprint: Fingerprint(all, QueuePolicy{Slots: 1}, "")}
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
			if room := QueueRoom(c.is, QueuePolicy{Slots: c.slots}) > 0; room != c.wantRoom {
				t.Fatalf("room %v, want %v", room, c.wantRoom)
			}
			r := RefineNow{Fetched: true, FreeSlot: true, Fingerprint: Fingerprint(c.is, QueuePolicy{Slots: c.slots}, ""), Last: last(c.was), Now: now, Timeout: 45 * time.Minute}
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
// someone else filed or changed meanwhile makes the next round due, even on
// a bead the round wrote; its own moves and ideas do not.
func TestRoundFingerprint(t *testing.T) {
	const slots = 2
	b := func(id, title string, labels ...string) beadtype.Bead {
		return beadtype.Bead{ID: id, Title: title, Status: beadtype.StatusOpen, Labels: labels}
	}
	a, dup, lead, rated := b("a", "A"), b("d", "Dup"), b("l", "Lead's"), b("r", "Rated")
	dup.CreatedBy = ActorRefine
	later := beadtype.Bead{ID: "u", Title: "Later", Status: beadtype.StatusDeferred}
	before := []beadtype.Bead{a, dup, lead, rated, later}
	shaped := b("a", "A, shaped", beadtype.Ready, Refined, "size:s")
	ratedNow := b("r", "Rated", UrgentYes)
	updated := beadtype.Bead{ID: "u", Title: "Later, sharper", Status: beadtype.StatusDeferred, Labels: []string{"size:m"}}
	idea := beadtype.Bead{ID: "i", Title: "Idea", Status: beadtype.StatusDeferred, CreatedBy: ActorRefine, Labels: []string{beadtype.SourceLabel(beadtype.Refine)}}
	writes := []RoundWrite{
		{ID: "a", Text: &beadtype.Spec{Title: "A, shaped"}, Status: beadtype.StatusOpen, Add: []string{beadtype.Ready, Refined, "size:s"}},
		{ID: "d", Status: beadtype.StatusClosed}, // not listed after
		{ID: "r", Add: []string{UrgentYes}},
		{ID: "u", Text: &beadtype.Spec{Title: "Later, sharper"}, Add: []string{"size:m"}},
		{ID: "i", Filed: true, Text: &beadtype.Spec{Source: beadtype.Refine, Title: "Idea", Status: beadtype.StatusDeferred}},
	}
	ownAfter := []beadtype.Bead{shaped, lead, ratedNow, updated, idea}
	retitled := func(x beadtype.Bead, title string) beadtype.Bead { x.Title = title; return x }
	// with is ownAfter with bead i replaced by x.
	with := func(i int, x beadtype.Bead) []beadtype.Bead {
		out := slices.Clone(ownAfter)
		out[i] = x
		return out
	}
	for _, c := range []struct {
		name   string
		after  []beadtype.Bead
		writes []RoundWrite
		due    bool
	}{
		{"nothing written", before, nil, false},
		{"its own moves and idea", ownAfter, writes, false},
		{"another bead edited meanwhile", with(1, b("l", "Lead's, sharper")), writes, true},
		{"a bead filed meanwhile", append(slices.Clone(ownAfter), b("n", "New")), writes, true},
		{"edited meanwhile, nothing written", []beadtype.Bead{a, dup, b("l", "Lead's, sharper"), rated, later}, nil, true},
		{"a bead it rated retitled meanwhile", with(2, retitled(ratedNow, "Rated, retitled")), writes, true},
		{"a deferred bead it updated retitled after", with(3, retitled(updated, "Later, the lead's")), writes, true},
		{"a deferred bead it updated reopened after", with(3, func() beadtype.Bead { x := updated; x.Status = beadtype.StatusOpen; return x }()), writes, true},
		{"its idea edited after", with(4, retitled(idea, "Idea, the lead's")), writes, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			last := LastRefine{Fingerprint: RoundFingerprint(before, c.writes, QueuePolicy{Slots: slots}, "brief")}
			r := RefineNow{Fetched: true, FreeSlot: true, Fingerprint: Fingerprint(c.after, QueuePolicy{Slots: slots}, "brief"), Last: last}
			if due := RefineDue(r); due != c.due {
				t.Errorf("next round due %v, want %v", due, c.due)
			}
		})
	}
}

// Nothing the factory does by itself starts rounds without end. Each case
// runs RefineDue tick by tick over a span: after a round that applied, its
// own moves, code's priority recomputes and the queue room its moves took
// start no second round; rounds that fail every time back off to the cap.
func TestRefineRoundsSettle(t *testing.T) {
	const slots = 2
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	backlog := []beadtype.Bead{
		{ID: "a", Title: "A", Status: beadtype.StatusOpen},
		{ID: "b", Title: "B", Status: beadtype.StatusOpen, Priority: 3},
	}
	// A round makes a ready, rates b and files an idea.
	after := []beadtype.Bead{
		{ID: "a", Title: "A", Status: beadtype.StatusOpen, Labels: []string{beadtype.Ready, Refined}},
		{ID: "b", Title: "B", Status: beadtype.StatusOpen, Priority: 3, Labels: []string{UrgentYes}},
		{ID: "i", Title: "Idea", Status: beadtype.StatusDeferred, CreatedBy: ActorRefine, Labels: []string{UrgentNo, beadtype.SourceLabel(beadtype.Refine)}},
	}
	writes := []RoundWrite{
		{ID: "a", Status: beadtype.StatusOpen, Add: []string{beadtype.Ready, Refined}},
		{ID: "b", Add: []string{UrgentYes}},
		{ID: "i", Filed: true, Text: &beadtype.Spec{Source: beadtype.Refine, Title: "Idea", Status: beadtype.StatusDeferred, Labels: []string{UrgentNo}}},
	}
	// The ticks after it: code recomputes the priorities, then a joins the
	// queue.
	releveled := slices.Clone(after)
	releveled[1].Priority, releveled[2].Priority = 1, 4
	queuedA := slices.Clone(releveled)
	queuedA[0].Labels = []string{beadtype.StageImplement, Refined}
	ticksAfter := [][]beadtype.Bead{after, releveled, queuedA}
	for _, c := range []struct {
		name     string
		fail     bool
		span     time.Duration
		wantGaps []int // minutes between round starts
	}{
		{"a round that applied, then its own writes", false, 12 * time.Hour, nil},
		{"every round fails", true, 30 * time.Hour, []int{10, 20, 40, 80, 160, 320, 360, 360, 360}},
	} {
		t.Run(c.name, func(t *testing.T) {
			const tick = 45 * time.Second
			var last LastRefine
			var starts []time.Time
			all, since := backlog, -1 // since: ticks since a round that applied
			for now := start; now.Before(start.Add(c.span)); now = now.Add(tick) {
				if since >= 0 {
					all = ticksAfter[min(since, len(ticksAfter)-1)]
					since++
				}
				r := RefineNow{Fetched: true, FreeSlot: true, Fingerprint: Fingerprint(all, QueuePolicy{Slots: slots}, ""), Last: last, Now: now, Timeout: 45 * time.Minute}
				if !RefineDue(r) {
					continue
				}
				starts = append(starts, now)
				end := NotApplied
				if !c.fail {
					end = EndFingerprint(true, false, RoundFingerprint(all, writes, QueuePolicy{Slots: slots}, ""))
					since = 0
				}
				last = last.Next(events.Event{Event: events.RefineStarted, Run: "r", Time: now})
				last = last.Next(events.Event{Event: events.RefineEnded, Run: "r", Time: now.Add(time.Minute), Detail: end})
			}
			var gaps []int
			for i := 1; i < len(starts); i++ {
				gaps = append(gaps, int(starts[i].Sub(starts[i-1])/time.Minute))
			}
			if len(starts) == 0 || !slices.Equal(gaps, c.wantGaps) {
				t.Errorf("%d rounds, gaps %v minutes; want gaps %v", len(starts), gaps, c.wantGaps)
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

// refined is what RefineMove writes for move m on cur, with no state, which
// must be allowed. Its Remove is cut to the labels cur carries.
func refined(t *testing.T, cur *beadtype.Bead, m contract.Move) RefineWrite {
	t.Helper()
	u, err := RefineMove(cur, State{}, m, false)
	if err != nil {
		t.Fatal(err)
	}
	u.Remove = slices.DeleteFunc(u.Remove, func(l string) bool { return !cur.Has(l) })
	return u
}

// A refinement spec sets or clears tier:advanced along with the size.
// (TestRefineMoveRating covers the rating's labels.)
func TestRefineMoveTier(t *testing.T) {
	spec := func(adv bool) *contract.Respec {
		return &contract.Respec{Title: "t", Description: "d", Design: "Advanced: x", Size: "s", Advanced: adv, Rating: contract.Rating{Urgent: "no"}}
	}
	for _, c := range []struct {
		name        string
		labels      []string
		advanced    bool
		add, remove []string
	}{
		{"marks it", nil, true, []string{"size:s", beadtype.TierAdvanced}, nil},
		{"clears it", []string{"size:m", beadtype.TierAdvanced}, false, []string{"size:s"}, []string{"size:m", beadtype.TierAdvanced}},
		{"leaves an unmarked bead", nil, false, []string{"size:s"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beadtype.Bead{ID: "b-1", Status: "open", Labels: append([]string{UrgentNo}, c.labels...)} // rated already
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: spec(c.advanced)})
			if !slices.Equal(u.Add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", u.Add, u.Remove, c.add, c.remove)
			}
		})
	}
}

// Reshaping a retro bead keeps the retro's trail, so the next retro still
// finds it; another bead's description is the spec's alone.
func TestRefineMoveKeepsRetroTrail(t *testing.T) {
	trail := "Items: f-1\n\n<!-- factory-retro key=loops at=2026-12-04T18:00:00Z -->"
	spec := &contract.Respec{Title: "t", Description: "You get: x.", Size: "s", Rating: contract.Rating{Urgent: "no"}}
	for _, c := range []struct {
		name   string
		labels []string
		want   string
	}{
		{"retro bead", []string{RetroLabel}, "You get: x.\n\nItems: f-1\n<!-- factory-retro key=loops at=2026-12-04T18:00:00Z -->"},
		{"other bead", nil, "You get: x."},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beadtype.Bead{ID: "b-1", Status: "open", Description: "## Problem\np\n\n" + trail, Labels: c.labels}
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "ready", Spec: spec})
			if u.Text == nil || u.Text.Description != c.want {
				t.Errorf("description %q, want %q", u.Text.Description, c.want)
			}
			if rbs, _ := RetroBeads([]beadtype.Bead{{ID: "b-1", Status: "open", Description: u.Text.Description}}, nil); c.labels != nil && (len(rbs) != 1 || rbs[0].Key != "loops") {
				t.Errorf("the shaped bead is not the retro's any more: %+v", rbs)
			}
		})
	}
}

// An update move's risks replace the bead's: it adds the label for each one
// named and removes any other risk label.
func TestRefineMoveRisks(t *testing.T) {
	spec := func(risks ...string) *contract.Respec {
		return &contract.Respec{Title: "t", Description: "d", Size: "s", Risks: risks, Rating: contract.Rating{Urgent: "no"}}
	}
	for _, c := range []struct {
		name        string
		labels      []string
		risks       []string
		add, remove []string
	}{
		{"ci-workflows adds allow:github", nil, []string{"ci-workflows"}, []string{"size:s", beadtype.AllowWorkflows}, nil},
		{"other risk adds risk: label", nil, []string{"security"}, []string{"size:s", "risk:security"}, nil},
		{"multiple risks", nil, []string{"ci-workflows", "stored-data"}, []string{"size:s", beadtype.AllowWorkflows, "risk:stored-data"}, nil},
		{"a risk no longer named comes off", []string{beadtype.AllowWorkflows, "risk:security"}, []string{"security"}, []string{"size:s"}, []string{beadtype.AllowWorkflows}},
		{"none named: all come off", []string{beadtype.AllowWorkflows, "risk:security"}, nil, []string{"size:s"}, []string{beadtype.AllowWorkflows, "risk:security"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beadtype.Bead{ID: "b-1", Status: "open", Labels: append([]string{UrgentNo}, c.labels...)} // rated already
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: spec(c.risks...)})
			if !slices.Equal(u.Add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", u.Add, u.Remove, c.add, c.remove)
			}
		})
	}
}

// A risk the spec has as covered by its goal is marked covered; one it now
// leaves to the lead loses the mark, and one it drops loses the approval too.
func TestRefineMoveCovered(t *testing.T) {
	design := contract.CoveredRisks{{Risk: "design", Quote: "restructure code"}}
	for _, c := range []struct {
		name        string
		labels      []string
		risks       []string
		covered     contract.CoveredRisks
		add, remove []string
	}{
		{"covered", nil, nil, design, []string{"size:s", "risk:design", "covered:design"}, nil},
		{"beside one for the lead", nil, []string{"dependency"}, design, []string{"size:s", "risk:dependency", "risk:design", "covered:design"}, nil},
		{"no longer covered: the lead's to allow", []string{"risk:design", "covered:design"}, []string{"design"}, nil, []string{"size:s"}, []string{"covered:design"}},
		{"no longer named", []string{"risk:design", "covered:design"}, nil, nil, []string{"size:s"}, []string{"risk:design", "covered:design"}},
		{"approved, now covered: the approval was for the old spec", []string{"risk:design", "approved:design"}, nil, design, []string{"size:s", "covered:design"}, []string{"approved:design"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beadtype.Bead{ID: "b-1", Status: "open", Labels: append([]string{UrgentNo, "goal:sound-code"}, c.labels...)}
			sp := &contract.Respec{Title: "t", Description: "d", Size: "s", Risks: c.risks, Covered: c.covered, Rating: contract.Rating{Urgent: "no", Goal: "sound-code"}}
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: sp})
			if !slices.Equal(u.Add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", u.Add, u.Remove, c.add, c.remove)
			}
		})
	}
}

// A spec's rating replaces the bead's urgency and goal labels.
func TestRefineMoveRating(t *testing.T) {
	for _, c := range []struct {
		name        string
		labels      []string
		rating      contract.Rating
		add, remove []string
	}{
		{"rates an unrated bead", []string{"size:s"}, contract.Rating{Urgent: "no", Goal: "export"}, []string{UrgentNo, GoalPrefix + "export"}, nil},
		{"rerates", []string{"size:s", UrgentNo, GoalPrefix + "export"}, contract.Rating{Urgent: "yes"},
			[]string{UrgentYes}, []string{UrgentNo, GoalPrefix + "export"}},
		{"keeps it", []string{"size:s", UrgentNo}, contract.Rating{Urgent: "no"}, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beadtype.Bead{ID: "b-1", Status: "open", Labels: c.labels}
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: &contract.Respec{Title: "t", Description: "d", Size: "s", Rating: c.rating}})
			add := slices.DeleteFunc(slices.Clone(u.Add), func(l string) bool { return l == "size:s" })
			if !slices.Equal(add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", add, u.Remove, c.add, c.remove)
			}
		})
	}
}

// Each refinement move takes its status and lifecycle labels from the move
// table, which refuses a move the bead's state does not allow.
func TestRefineMoves(t *testing.T) {
	spec := &contract.Respec{Title: "t", Description: "d", Criteria: []string{"c"}, Design: "Out of scope: x", Size: "s", Rating: contract.Rating{Urgent: "no"}}
	risky, approved := beadtype.RiskLabel("security"), beadtype.ApprovedLabel("security")
	for _, c := range []struct {
		name     string
		status   string
		labels   []string
		state    State
		move     contract.Move
		closable bool
		refused  bool
		want     string // the status after
		has, not []string
	}{
		{name: "ready", status: beadtype.StatusOpen, move: contract.Move{Action: "ready", Spec: spec}, want: beadtype.StatusOpen,
			has: []string{beadtype.Ready, Refined, "size:s", UrgentNo}},
		{name: "ready from Later", status: beadtype.StatusDeferred, labels: []string{RefineSent}, move: contract.Move{Action: "ready", Spec: spec},
			want: beadtype.StatusOpen, has: []string{beadtype.Ready, Refined, RefineSent}},
		{name: "ready dropping a risk drops its approval", status: beadtype.StatusOpen, labels: []string{beadtype.Ready, risky, approved},
			move: contract.Move{Action: "ready", Spec: spec}, want: beadtype.StatusOpen, has: []string{beadtype.Ready, Refined}, not: []string{risky, approved}},
		{name: "ready keeping an edited risk drops its approval", status: beadtype.StatusOpen, labels: []string{beadtype.Ready, risky, approved},
			move: contract.Move{Action: "ready", Spec: &contract.Respec{Title: "t", Description: "d", Size: "s", Risks: []string{"security"}, Rating: contract.Rating{Urgent: "no"}}},
			want: beadtype.StatusOpen, has: []string{beadtype.Ready, Refined, risky}, not: []string{approved}},
		{name: "ready on a bead the lead set aside", status: beadtype.StatusDeferred, labels: []string{beadtype.SetAside}, move: contract.Move{Action: "ready", Spec: spec}, refused: true},
		{name: "ready after a failed replan", status: beadtype.StatusOpen, state: State{ReplanFailed: "no plan"}, move: contract.Move{Action: "ready", Spec: spec}, refused: true},
		{name: "plan", status: beadtype.StatusOpen, labels: []string{beadtype.Ready}, move: contract.Move{Action: "plan"}, want: beadtype.StatusOpen,
			has: []string{beadtype.Replan, RefineSent}, not: []string{beadtype.Ready}},
		{name: "plan from Later", status: beadtype.StatusDeferred, move: contract.Move{Action: "plan"}, want: beadtype.StatusOpen, has: []string{beadtype.Replan, RefineSent}},
		{name: "plan on a shaped bead", status: beadtype.StatusOpen, labels: []string{beadtype.Ready, Refined}, move: contract.Move{Action: "plan"}, refused: true},
		{name: "defer", status: beadtype.StatusOpen, labels: []string{beadtype.Ready}, move: contract.Move{Action: "defer"}, want: beadtype.StatusDeferred, has: []string{beadtype.Ready}},
		{name: "defer clears a queue request", status: beadtype.StatusOpen, labels: []string{QueueRequest}, move: contract.Move{Action: "defer"},
			want: beadtype.StatusDeferred, not: []string{QueueRequest}},
		{name: "defer in Later", status: beadtype.StatusDeferred, move: contract.Move{Action: "defer"}, refused: true},
		{name: "close", status: beadtype.StatusDeferred, labels: []string{beadtype.Ready, "size:s"}, move: contract.Move{Action: "close", Reason: " repeats t-1 "}, closable: true,
			want: beadtype.StatusClosed, has: []string{"size:s"}, not: []string{beadtype.Ready}},
		{name: "close what is not refinement's to close", status: beadtype.StatusOpen, move: contract.Move{Action: "close", Reason: "why"}, refused: true},
		{name: "update without a spec", status: beadtype.StatusOpen, move: contract.Move{Action: "update"}, refused: true},
		{name: "unknown action", status: beadtype.StatusOpen, move: contract.Move{Action: "merge", Spec: spec}, refused: true},
		{name: "update", status: beadtype.StatusDeferred, labels: []string{beadtype.Ready, risky, approved}, move: contract.Move{Action: "update", Spec: spec},
			want: beadtype.StatusDeferred, has: []string{beadtype.Ready, "size:s"}, not: []string{risky, approved, Refined}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beadtype.Bead{ID: "b-1", Status: c.status, Labels: c.labels}
			u, err := RefineMove(cur, c.state, c.move, c.closable)
			if c.refused {
				if err == nil {
					t.Fatalf("allowed: %+v", u)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			after := *cur
			if u.Status != "" {
				after.Status = u.Status
			}
			after.Labels = append(slices.DeleteFunc(slices.Clone(cur.Labels), func(l string) bool { return slices.Contains(u.Remove, l) }), u.Add...)
			if after.Status != c.want {
				t.Errorf("status %q, want %q", after.Status, c.want)
			}
			for _, l := range c.has {
				if !after.Has(l) {
					t.Errorf("%s is missing: %v", l, after.Labels)
				}
			}
			for _, l := range c.not {
				if after.Has(l) {
					t.Errorf("%s is still on: %v", l, after.Labels)
				}
			}
		})
	}
}

// A spec's text replaces the bead's and keeps its priority; a move without a
// spec writes no text.
func TestRefineMoveText(t *testing.T) {
	cur := &beadtype.Bead{ID: "b-1", Status: beadtype.StatusOpen, Priority: 1, Title: "old", Description: "old"}
	rs := &contract.Respec{Title: "t", Description: "d", Criteria: []string{"c"}, Design: "Out of scope: x", Size: "s", Rating: contract.Rating{Urgent: "yes"}}
	for _, action := range []string{"ready", "update"} {
		t.Run(action, func(t *testing.T) {
			w, err := RefineMove(cur, State{}, contract.Move{ID: "b-1", Action: action, Spec: rs}, false)
			if err != nil {
				t.Fatal(err)
			}
			want := beadtype.Spec{Title: "t", Description: "d", Acceptance: rs.Acceptance(), Design: "Out of scope: x", Priority: 1}
			if w.Text == nil || !reflect.DeepEqual(*w.Text, want) {
				t.Errorf("text %+v, want %+v", w.Text, want)
			}
		})
	}
	w, err := RefineMove(cur, State{}, contract.Move{ID: "b-1", Action: "defer"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if w.Text != nil {
		t.Errorf("a defer writes text: %+v", w.Text)
	}
}

// A spec's write paths replace the state's, sorted and without repeats; a
// move without a spec keeps the state's, and the rest of the state stays.
func TestRefineMoveState(t *testing.T) {
	state := State{Failures: 2, WritePaths: []string{"old.go"}}
	spec := func(paths ...string) *contract.Respec {
		return &contract.Respec{Title: "t", Description: "d", Criteria: []string{"c"}, Design: "Out of scope: x", Size: "s",
			Rating: contract.Rating{Urgent: "no"}, WritePaths: paths}
	}
	for _, c := range []struct {
		name string
		move contract.Move
		want []string
	}{
		{"ready", contract.Move{Action: "ready", Spec: spec("b.go", "a/", "b.go", "a/")}, []string{"a/", "b.go"}},
		{"update", contract.Move{Action: "update", Spec: spec("b.go", "a/", "b.go")}, []string{"a/", "b.go"}},
		{"a spec naming none clears them", contract.Move{Action: "update", Spec: spec()}, nil},
		{"defer keeps them", contract.Move{Action: "defer"}, []string{"old.go"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var given []string
			if c.move.Spec != nil {
				given = slices.Clone(c.move.Spec.WritePaths)
			}
			w, err := RefineMove(&beadtype.Bead{ID: "b-1", Status: beadtype.StatusOpen}, state, c.move, false)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(w.State.WritePaths, c.want) || w.State.Failures != state.Failures {
				t.Errorf("state %+v, want write paths %v and the failure count kept", w.State, c.want)
			}
			if c.move.Spec != nil && !slices.Equal(c.move.Spec.WritePaths, given) {
				t.Errorf("the move's write paths were reordered: %v", c.move.Spec.WritePaths)
			}
		})
	}
}

// An idea is filed whole and set aside, with its rating as labels and the
// priority the rating gives it.
func TestIdeaSpec(t *testing.T) {
	goals := Goals{"export", "docs"}
	for _, c := range []struct {
		name     string
		rating   contract.Rating
		priority int
		labels   []string
	}{
		{"the focus goal", contract.Rating{Urgent: "no", Goal: "export"}, 2, []string{"urgent:no", "goal:export"}},
		{"another goal", contract.Rating{Urgent: "no", Goal: "docs"}, 3, []string{"urgent:no", "goal:docs"}},
		{"no goal", contract.Rating{Urgent: "no"}, 4, []string{"urgent:no"}},
		{"a goal no longer in the brief", contract.Rating{Urgent: "no", Goal: "gone"}, 4, []string{"urgent:no", "goal:gone"}},
		{"urgent", contract.Rating{Urgent: "yes"}, 1, []string{"urgent:yes"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := IdeaSpec(contract.Idea{Title: "Drop the dead helper", Type: "chore", Description: "nothing calls it", Rating: c.rating}, goals)
			want := beadtype.Spec{Source: beadtype.Refine, Title: "Drop the dead helper", Type: "chore", Description: "nothing calls it",
				Priority: c.priority, Status: beadtype.StatusDeferred, Labels: c.labels}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("IdeaSpec = %+v, want %+v", got, want)
			}
		})
	}
}
