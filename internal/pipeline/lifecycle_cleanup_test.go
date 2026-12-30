package pipeline

import (
	"reflect"
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestClosedLeftovers(t *testing.T) {
	asks := State{Planning: []contract.Question{{}}, Answer: "A", PlanRounds: 1}
	closed := func(labels ...string) beadtype.Bead { return lifecycleFixture(beadtype.StatusClosed, labels...) }
	dropped := closed()
	dropped.CloseReason = DroppedReason(LeadDrop)
	paths := State{WritePaths: []string{"other.txt"}, ObservedPaths: []string{"shared.txt"}}
	for _, tc := range []struct {
		name  string
		bead  beadtype.Bead
		state State
		left  bool
		write bool // the update changes the stored state
	}{
		{name: "replan", bead: closed(beadtype.Replan), left: true},
		{name: "refine-sent", bead: closed(RefineSent), left: true},
		{name: "queue-request", bead: closed(QueueRequest), left: true},
		{name: "needs-human", bead: closed(beadtype.NeedsHuman), left: true},
		{name: "drop-requested", bead: closed(beadtype.DropRequested), left: true},
		{name: "dropped with only observed paths left", bead: dropped, state: paths, left: true, write: true},
		{name: "ordinary close keeps published paths", bead: closed(beadtype.StageMerge), state: paths},
		{name: "planning-questions", bead: closed(), state: asks, left: true, write: true},
		{name: "interrupted plan edit", bead: closed(PlanEditPending), state: State{PlanEdit: &PlanEdit{}, Answer: "A"}, left: true, write: true},
		{name: "replan-failed", bead: closed(), state: State{ReplanFailed: "no", Answer: "A"}, left: true, write: true},
		{name: "every-marker", bead: closed(pendingLabels...), state: State{Planning: asks.Planning, ReplanFailed: "no"}, left: true, write: true},
		{name: "keeps-the-rest", bead: closed(RefineSent, beadtype.Ready, Refined, beadtype.StageMerge), state: asks, left: true, write: true},
		{name: "closed-with-none", bead: closed(beadtype.Ready, Refined, beadtype.StageMerge), state: State{Answer: "A"}},
		{name: "open", bead: lifecycleFixture(beadtype.StatusOpen, RefineSent), state: asks},
		{name: "blocked", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.NeedsHuman)},
		{name: "deferred", bead: lifecycleFixture(beadtype.StatusDeferred, QueueRequest), state: State{ReplanFailed: "no"}},
		{name: "new", bead: lifecycleFixture("", beadtype.DropRequested)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: tc.bead, State: tc.state}
			u, write, left := ClosedLeftovers(&tc.bead, tc.state)
			if left != tc.left || write != tc.write {
				t.Fatalf("left = %v, write state = %v; want %v, %v", left, write, tc.left, tc.write)
			}
			if !left {
				if !reflect.DeepEqual(u, LifecycleUpdate{}) {
					t.Errorf("update = %+v, want none", u)
				}
				return
			}
			want := tc.state
			want.Planning, want.ReplanFailed, want.PlanEdit = nil, "", nil
			remove := pendingLabels
			if tc.bead.CloseReason == dropped.CloseReason {
				want.ObservedPaths = nil
				remove = nil
			}
			if !slices.Equal(u.Remove, remove) || len(u.Add) != 0 {
				t.Errorf("removes %v and adds %v, want exactly %v off", u.Remove, u.Add, remove)
			}
			if write == reflect.DeepEqual(u.State, tc.state) {
				t.Errorf("write state = %v, with state %+v from %+v", write, u.State, tc.state)
			}
			if !reflect.DeepEqual(u.State, want) {
				t.Errorf("state = %+v, want %+v", u.State, want)
			}
			next := replayLifecycle(in, u)
			kept := slices.DeleteFunc(slices.Clone(tc.bead.Labels), func(l string) bool { return slices.Contains(remove, l) })
			if !slices.Equal(next.Bead.Labels, kept) {
				t.Errorf("labels = %v, want %v", next.Bead.Labels, kept)
			}
			if phase, err := Lifecycle(next); err != nil || phase != LifecycleClosed {
				t.Errorf("Lifecycle = %q, %v; want %q", phase, err, LifecycleClosed)
			}
			if _, _, again := ClosedLeftovers(&next.Bead, next.State); again {
				t.Error("the cleared bead still has leftovers")
			}
		})
	}
}

func TestLegacyLater(t *testing.T) {
	asks := State{Planning: []contract.Question{{}}}
	for _, tc := range []struct {
		name   string
		bead   beadtype.Bead
		state  State
		old    bool
		write  bool // the update changes the stored state
		status string
		remove []string
	}{
		{name: "not-set-aside", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.Ready)},
		{name: "the-one-encoding", bead: lifecycleFixture(beadtype.StatusDeferred, beadtype.SetAside)},
		{name: "closed", bead: lifecycleFixture(beadtype.StatusClosed, beadtype.SetAside), old: true, status: beadtype.StatusClosed, remove: []string{beadtype.SetAside}},
		{name: "closed-without-set-aside", bead: lifecycleFixture(beadtype.StatusClosed)},
		{name: "taken-back", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-keeps-its-shape", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside, beadtype.Ready, Refined), old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-with-leftovers", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside, beadtype.Replan, RefineSent, QueueRequest), old: true, write: true, status: beadtype.StatusDeferred, remove: []string{beadtype.Replan, RefineSent, QueueRequest, Refined}},
		{name: "taken-back-with-the-planner's-questions", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: asks, old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-before-its-replan-failed", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: State{ReplanFailed: "no"}, old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-with-nothing-to-clear", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: State{V: StateVersion, LeadAnswers: []contract.LeadAnswer{{Text: "kept"}}}, old: true, status: beadtype.StatusDeferred},
		{name: "taken-back-with-an-empty-question-list", bead: lifecycleFixture(beadtype.StatusOpen, beadtype.SetAside), state: State{V: StateVersion, Planning: []contract.Question{}}, old: true, write: true, status: beadtype.StatusDeferred},
		{name: "staged", bead: lifecycleFixture(beadtype.StatusInProgress, beadtype.SetAside, Refined, beadtype.StageImplement), old: true, status: beadtype.StatusInProgress, remove: []string{beadtype.SetAside}},
		{name: "taken-back-while-blocked", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside), old: true, write: true, status: beadtype.StatusDeferred},
		{name: "taken-back-while-blocked-with-a-request", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside, QueueRequest, RefineSent), old: true, write: true, status: beadtype.StatusDeferred, remove: []string{QueueRequest, RefineSent}},
		{name: "blocked-and-claimed", bead: beadtype.Bead{Status: beadtype.StatusBlocked, Assignee: "run-1", Labels: []string{beadtype.SetAside, Refined, beadtype.StageCI}}, old: true, status: beadtype.StatusBlocked, remove: []string{beadtype.SetAside}},
		{name: "taken-back-while-held", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside, beadtype.NeedsHuman), state: asks, old: true, write: true, status: beadtype.StatusDeferred, remove: []string{beadtype.NeedsHuman}},
		{name: "held-at-a-stage", bead: lifecycleFixture(beadtype.StatusBlocked, beadtype.SetAside, beadtype.NeedsHuman, Refined, beadtype.StageCI), old: true, status: beadtype.StatusBlocked, remove: []string{beadtype.SetAside}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := LifecycleInput{Bead: tc.bead, State: tc.state}
			u, write, old := LegacyLater(&tc.bead, tc.state)
			if old != tc.old || write != tc.write {
				t.Fatalf("old = %v, write state = %v; want %v, %v", old, write, tc.old, tc.write)
			}
			if !old {
				if !reflect.DeepEqual(u, LifecycleUpdate{}) {
					t.Errorf("update = %+v, want none", u)
				}
				return
			}
			if write && u.State.Planning != nil {
				t.Errorf("planning = %#v, want it cleared", u.State.Planning)
			}
			if write == reflect.DeepEqual(u.State, tc.state) {
				t.Errorf("write state = %v, with state %+v from %+v", write, u.State, tc.state)
			}
			next := replayLifecycle(in, u)
			if next.Bead.Status != tc.status {
				t.Errorf("status = %s, want %s", next.Bead.Status, tc.status)
			}
			if slices.ContainsFunc(tc.remove, next.Bead.Has) || len(u.Add) != 0 {
				t.Errorf("labels %v (added %v), want none of %v and nothing added", next.Bead.Labels, u.Add, tc.remove)
			}
			if _, err := Lifecycle(next); err != nil {
				t.Errorf("migrated to an illegal state: %v", err)
			}
			if tc.status == beadtype.StatusDeferred && (!next.Bead.Has(beadtype.SetAside) || len(next.State.Planning) != 0 || next.State.ReplanFailed != "") {
				t.Errorf("migrated to %v with %d questions, want Not now's encoding", next.Bead.Labels, len(next.State.Planning))
			}
			if _, _, again := LegacyLater(&next.Bead, next.State); again {
				t.Error("the migrated bead still reads as the old encoding")
			}
		})
	}
}
