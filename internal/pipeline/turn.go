package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// SlotTurn is who took the last free run slot that a due refinement round and a
// new build both waited for. A low cap would otherwise let one side starve
// the other: builds drain the queue before refinement refills it, or a round
// holds the slot while ready beads wait.
type SlotTurn string

const (
	TurnBuild  SlotTurn = "build"
	TurnRefine SlotTurn = "refine"
)

// RefineTurn is the detail of a refine.started event whose round took a
// contested slot: its turn.
const RefineTurn = "its turn"

// TakeTurns shares a tick's free slots between the runs Schedule picked and a
// due refinement round. Reviews and changes on open PRs keep their slots
// whatever the round. When a round that may make beads ready (room) and a
// new build both want the last free slot, the side that did not take the
// last contested slot takes it, builds first when neither has; a round with
// no room takes no turn. It returns the runs to start and the proposed
// turn, "" when no slot was contested.
func TakeTurns(picks []Candidate, free int, refineDue, room bool, last SlotTurn) ([]Candidate, SlotTurn) {
	if !refineDue || !room || len(picks) < free {
		return picks, ""
	}
	build := -1 // the last new build picked: the one a round's turn displaces
	for i, c := range picks {
		if c.Start.Mode == contract.ModeNew {
			build = i
		}
	}
	switch {
	case build < 0:
		return picks, ""
	case last == TurnBuild:
		return slices.Delete(slices.Clone(picks), build, build+1), TurnRefine
	}
	return picks, TurnBuild
}

// Settle returns the contested turn after the start attempts. A build
// only costs refinement a turn if it leaves no slot for the round.
func (t SlotTurn) Settle(freeSlot bool) SlotTurn {
	if t == TurnBuild && freeSlot {
		return ""
	}
	return t
}

// TookTurn is l after the round used up its turn at a contested slot,
// whether it started or not: the next contested slot is a build's.
func (l LastRefine) TookTurn() LastRefine {
	l.Turn = TurnRefine
	return l
}

// Next is l after the refinement event e, as the event log records it.
func (l LastRefine) Next(e events.Event) LastRefine {
	switch e.Event {
	case events.RefineStarted:
		l = LastRefine{Run: e.Run, Started: e.Time, Fails: l.Fails, Turn: l.Turn}
		if e.Detail == RefineTurn {
			l = l.TookTurn()
		}
	case events.RefineEnded:
		if e.Run == l.Run {
			l.Ended, l.Fingerprint = e.Time, e.Detail
			l.Fails++
			if e.Detail != NotApplied && e.Detail != LostRound {
				l.Fails = 0
			}
		}
	case events.RefineWaited:
		l.Turn = TurnBuild
	}
	return l
}
