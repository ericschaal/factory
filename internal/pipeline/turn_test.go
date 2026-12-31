package pipeline

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

func TestTakeTurns(t *testing.T) {
	build := func(id string) Candidate {
		return Candidate{Bead: bead(id, beadtype.StageImplement), Start: Start{Mode: contract.ModeNew}}
	}
	review := Candidate{Bead: bead("r", beadtype.StageReview), Start: Start{Mode: contract.ModeReview}}
	changes := Candidate{Bead: bead("c", beadtype.StageChanges), Start: Start{Mode: contract.ModeChanges}}
	cases := []struct {
		name      string
		picks     []Candidate
		free      int
		due, room bool
		last      SlotTurn
		want      []string
		wantTook  SlotTurn
		wantRound bool // a slot is left for the round
	}{
		{"no round due: builds take every slot", []Candidate{build("b1")}, 1, false, true, TurnBuild, []string{"b1"}, "", false},
		{"no build waiting: the round takes the slot", nil, 1, true, true, TurnRefine, nil, "", true},
		{"a slot for each: no contest", []Candidate{build("b1")}, 2, true, true, TurnBuild, []string{"b1"}, "", true},
		{"neither went yet: the build goes first", []Candidate{build("b1")}, 1, true, true, "", []string{"b1"}, TurnBuild, false},
		{"the round went last: the build goes", []Candidate{build("b1")}, 1, true, true, TurnRefine, []string{"b1"}, TurnBuild, false},
		{"a build went last: the round goes", []Candidate{build("b1")}, 1, true, true, TurnBuild, nil, TurnRefine, true},
		{"the round displaces only the last build", []Candidate{build("b1"), build("b2")}, 2, true, true, TurnBuild, []string{"b1"}, TurnRefine, true},
		{"a review goes before both", []Candidate{review}, 1, true, true, TurnBuild, []string{"r"}, "", false},
		{"changes go before both", []Candidate{changes}, 1, true, true, TurnBuild, []string{"c"}, "", false},
		{"in-flight work keeps its slot on the round's turn", []Candidate{review, changes, build("b1")}, 3, true, true, TurnBuild, []string{"r", "c"}, TurnRefine, true},
		{"a round with no room takes no turn from a build", []Candidate{build("b1")}, 1, true, false, TurnBuild, []string{"b1"}, "", false},
		{"a round with no room takes a slot no build wanted", []Candidate{build("b1")}, 2, true, false, TurnBuild, []string{"b1"}, "", true},
		{"a round with no room and no build waiting", nil, 1, true, false, "", nil, "", true},
		{"in-flight work keeps its slot on the build's turn", []Candidate{review, build("b1")}, 2, true, true, TurnRefine, []string{"r", "b1"}, TurnBuild, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			orig := slices.Clone(c.picks)
			got, took := TakeTurns(c.picks, c.free, c.due, c.room, c.last)
			var ids []string
			for _, p := range got {
				ids = append(ids, p.Bead.ID)
			}
			if !slices.Equal(ids, c.want) || took != c.wantTook {
				t.Errorf("got %v, took %q; want %v, took %q", ids, took, c.want, c.wantTook)
			}
			if round := len(got) < c.free && c.due; round != c.wantRound {
				t.Errorf("a slot left for the round: %v, want %v", round, c.wantRound)
			}
			if !slices.Equal(c.picks, orig) {
				t.Error("the picks passed in changed")
			}
		})
	}
}

// The last contested pick is read back from the event log, so the turns
// survive a restart.
func TestLastRefineNextTurn(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		evs  []events.Event
		want SlotTurn
	}{
		{"none", nil, ""},
		{"a build took the slot", []events.Event{{Event: events.RefineWaited}}, TurnBuild},
		{"the round took its turn", []events.Event{{Event: events.RefineWaited}, {Event: events.RefineStarted, Run: "x", Detail: RefineTurn}}, TurnRefine},
		{"an uncontested round keeps the turn", []events.Event{{Event: events.RefineWaited}, {Event: events.RefineStarted, Run: "x"}, {Event: events.RefineEnded, Run: "x", Detail: "fp"}}, TurnBuild},
		{"a later build takes it back", []events.Event{{Event: events.RefineStarted, Run: "x", Detail: RefineTurn}, {Event: events.RefineEnded, Run: "x"}, {Event: events.RefineWaited}}, TurnBuild},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var l LastRefine
			for _, e := range c.evs {
				e.Time = at
				l = l.Next(e)
			}
			if l.Turn != c.want {
				t.Errorf("turn %q, want %q", l.Turn, c.want)
			}
		})
	}
	l := LastRefine{}.Next(events.Event{Event: events.RefineStarted, Run: "x", Time: at})
	l = l.Next(events.Event{Event: events.RefineEnded, Run: "y", Time: at.Add(time.Minute), Detail: "fp"})
	if !l.Ended.IsZero() {
		t.Error("another run's end ended the round")
	}
	l = l.Next(events.Event{Event: events.RefineEnded, Run: "x", Time: at.Add(time.Minute), Detail: "fp"})
	if l.Ended != at.Add(time.Minute) || l.Fingerprint != "fp" || l.Started != at {
		t.Errorf("round %+v", l)
	}
}

// The rounds in a row that applied nothing are read back from the event
// log: failed or lost ones count, one that applied starts again from none.
func TestLastRefineNextFails(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		ends []string
		want int
	}{
		{"none", nil, 0},
		{"one failed", []string{NotApplied}, 1},
		{"failed, then lost", []string{NotApplied, LostRound}, 2},
		{"three failed", []string{NotApplied, NotApplied, NotApplied}, 3},
		{"failed, then applied", []string{NotApplied, NotApplied, "fp"}, 0},
		{"applied, skipping a changed bead, then failed", []string{Outdated, NotApplied}, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var l LastRefine
			for i, d := range c.ends {
				run := fmt.Sprint("r", i)
				was := l.Fails
				l = l.Next(events.Event{Event: events.RefineStarted, Run: run, Time: at})
				if l.Fails != was {
					t.Errorf("a start changed fails from %d to %d", was, l.Fails)
				}
				l = l.Next(events.Event{Event: events.RefineEnded, Run: run, Time: at, Detail: d})
			}
			if l.Fails != c.want {
				t.Errorf("fails %d, want %d", l.Fails, c.want)
			}
		})
	}
}

func TestSlotTurnSettle(t *testing.T) {
	for _, tc := range []struct {
		name     string
		proposed SlotTurn
		freeSlot bool
		want     SlotTurn
	}{
		{"builds filled capacity", TurnBuild, false, TurnBuild},
		{"a slot remains after build attempts", TurnBuild, true, ""},
		{"refinement displaced a build", TurnRefine, true, TurnRefine},
		{"uncontested", "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.proposed.Settle(tc.freeSlot); got != tc.want {
				t.Errorf("settled turn = %q, want %q", got, tc.want)
			}
		})
	}
}
