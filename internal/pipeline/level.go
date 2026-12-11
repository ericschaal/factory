package pipeline

import (
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// A bead's priority is computed, not chosen. Refinement rates each bead it
// shapes with two facts, whether it is urgent and the product brief's goal it
// serves, and code turns them, with whether the bead is a bug, into a level
// (Level), writes it as the bead's priority, and recomputes it whenever the
// facts around it change: the brief's goals are reordered or removed, main
// turns red or green, or a bead it blocks moves. A bead nobody rated keeps
// the priority it was filed with.

// Urgency labels: whether something is broken or work is blocked right now,
// with no way around it. A bead carrying one is rated.
const (
	UrgentPrefix = "urgent:"
	UrgentYes    = UrgentPrefix + "yes"
	UrgentNo     = UrgentPrefix + "no"
)

// GoalPrefix labels the product brief goal a rated bead serves, by the
// goal's id; a rated bead with none serves no goal.
const GoalPrefix = beadtype.GoalPrefix

// PriorityPinned keeps the priority a person set: code does not compute it.
const PriorityPinned = "priority:pinned"

// Rated reports whether refinement rated b: it carries an urgency.
func Rated(b *beadtype.Bead) bool { return Urgency(b) != "" }

// Urgency is b's urgency, yes or no, "" when it is not rated: another
// urgent: label is not a rating.
func Urgency(b *beadtype.Bead) string {
	for _, l := range b.Labels {
		if l == UrgentYes || l == UrgentNo {
			return strings.TrimPrefix(l, UrgentPrefix)
		}
	}
	return ""
}

// Urgent reports whether b is rated urgent.
func Urgent(b *beadtype.Bead) bool { return Urgency(b) == "yes" }

// GoalOf is the id of the goal b serves, "" for none.
func GoalOf(b *beadtype.Bead) string {
	for _, l := range b.Labels {
		if g, ok := strings.CutPrefix(l, GoalPrefix); ok {
			return g
		}
	}
	return ""
}

// CoveredRisks are the risks of b, with state s, that the goal it serves
// covers, each with the goal's words quoted: those its latest spec recorded
// that its labels still mark covered, under the goal it still serves.
func CoveredRisks(b *beadtype.Bead, s State) []contract.Covered {
	var out []contract.Covered
	for _, c := range s.Covered {
		if c.Goal == GoalOf(b) && b.Has(beadtype.CoveredLabel(string(c.Risk))) && b.Has(beadtype.RiskLabel(string(c.Risk))) {
			out = append(out, c)
		}
	}
	return out
}

// StaleCovered are the covered marks to remove from the Backlog beads of
// all, by bead id: those of the risks CoveredRisks lists (states holds each
// bead's state, by id) whose quote brief's goal no longer says, or whose
// goal brief no longer has. The cover was checked against the brief when the
// spec was written; the lead rewording or removing the goal since withdraws
// the yes it stood for, so the risk waits for their Approve. A bead with a
// stage keeps the mark, as in RerateLabels.
func StaleCovered(all []beadtype.Bead, states map[string]State, brief contract.Brief) map[string][]string {
	out := map[string][]string{}
	for i := range all {
		b := &all[i]
		if b.Status == beadtype.StatusClosed || b.Stage() != "" {
			continue
		}
		for _, c := range CoveredRisks(b, states[b.ID]) {
			l := beadtype.CoveredLabel(string(c.Risk))
			if g := brief.Goal(c.Goal); (g == nil || !g.Says(c.Quote)) && !slices.Contains(out[b.ID], l) {
				out[b.ID] = append(out[b.ID], l)
			}
		}
	}
	return out
}

// GoalIdleFor is how long a goal's work must have all been closed, or since
// the lead last said Not yet to it, before the lead is asked whether it is
// done.
const GoalIdleFor = 7 * 24 * time.Hour

// IdleGoals are the goals of brief, in its order, that the lead is asked
// whether they are done at now: at least one bead in all was tagged with the
// goal, none of them is still open, the last of them closed GoalIdleFor ago
// or more, and the lead did not say Not yet to it (notYet, by goal id) within
// GoalIdleFor.
func IdleGoals(all []beadtype.Bead, brief contract.Brief, notYet map[string]time.Time, now time.Time) []contract.Goal {
	type work struct {
		open       bool
		lastClosed time.Time
	}
	byGoal := map[string]*work{}
	for i := range all {
		g := GoalOf(&all[i])
		if g == "" {
			continue
		}
		w := byGoal[g]
		if w == nil {
			w = &work{}
			byGoal[g] = w
		}
		if all[i].Status != beadtype.StatusClosed {
			w.open = true
		} else if at := closedAt(&all[i]); at.After(w.lastClosed) {
			w.lastClosed = at
		}
	}
	var idle []contract.Goal
	for _, g := range brief.Goals {
		w := byGoal[g.ID]
		if w == nil || w.open || now.Sub(w.lastClosed) < GoalIdleFor || now.Sub(notYet[g.ID]) < GoalIdleFor {
			continue
		}
		idle = append(idle, g)
	}
	return idle
}

// closedAt is when closed bead b closed. A write after the close moves its
// last update (the dispatcher's sweep of closed beads does), so that stands
// in only for a bead whose close bd did not date.
func closedAt(b *beadtype.Bead) time.Time {
	if b.ClosedAt.IsZero() {
		return b.UpdatedAt
	}
	return b.ClosedAt
}

// WithoutGoal is brief with goal id removed, the others in their order, so
// the focus stays first (or the next goal becomes it); ok is false when the
// brief has no such goal.
func WithoutGoal(brief contract.Brief, id string) (contract.Brief, bool) {
	i := slices.IndexFunc(brief.Goals, func(g contract.Goal) bool { return g.ID == id })
	if i < 0 {
		return brief, false
	}
	brief.Goals = slices.Delete(slices.Clone(brief.Goals), i, i+1)
	return brief, true
}

// RatingLabels is the label change that gives b, rated or not, the rating
// urgency (yes or no) and goal ("" for none).
func RatingLabels(b *beadtype.Bead, urgency, goal string) (add, remove []string) {
	want := []string{UrgentPrefix + urgency}
	if goal != "" {
		want = append(want, GoalPrefix+goal)
	}
	for _, l := range b.Labels {
		if (strings.HasPrefix(l, UrgentPrefix) || strings.HasPrefix(l, GoalPrefix)) && !slices.Contains(want, l) {
			remove = append(remove, l)
		}
	}
	for _, l := range want {
		if !b.Has(l) {
			add = append(add, l)
		}
	}
	return add, remove
}

// RerateLabels is RatingLabels for a rating that leaves b's spec as it is.
// A risk is covered by the goal the bead served when it was shaped: rated
// under another goal, or none, it is the lead's to allow. A Backlog bead
// loses the mark, so the risk waits for the lead's Approve. A bead with a
// stage keeps it: nothing asks for an Approve there, and the mark is what
// tells the review the lead never allowed the risk (beadtype.LeadAllowed),
// so it is allowed only if the review quotes the new goal, and goes to the
// lead otherwise.
func RerateLabels(b *beadtype.Bead, urgency, goal string) (add, remove []string) {
	add, remove = RatingLabels(b, urgency, goal)
	if GoalOf(b) != goal && b.Stage() == "" {
		for _, r := range beadtype.GoalCovered(b.Labels) {
			remove = append(remove, beadtype.CoveredLabel(r))
		}
	}
	return add, remove
}

// Computed reports whether code computes b's priority: it is rated and no
// one pinned it.
func Computed(b *beadtype.Bead) bool { return Rated(b) && !b.Has(PriorityPinned) }

// Goals is the product brief's goals as Level reads them: their ids, the
// focus first.
type Goals []string

// Level is the priority a bead's rating gives it, before what it blocks: P0
// urgent while main is red, P1 urgent, P2 the focus goal, P3 another goal or
// a bug, P4 the rest. A goal no longer in the brief counts as none. Urgent
// needs a check to confirm it for P0: today that is main's CI being red.
func Level(urgent, bug bool, goal string, goals Goals, mainRed bool) int {
	switch {
	case urgent && mainRed:
		return 0
	case urgent:
		return 1
	case goal != "" && len(goals) > 0 && goals[0] == goal:
		return 2
	case goal != "" && slices.Contains(goals, goal) || bug:
		return 3
	}
	return 4
}

// Levels is the priority of every not-closed bead of all whose priority
// code computes (Computed), by id. A bead takes the best level of any open
// bead it blocks, so work that unblocks a P1 is P1; a child of an epic with
// no goal of its own takes the epic's.
func Levels(all []beadtype.Bead, goals Goals, mainRed bool) map[string]int {
	byID := map[string]*beadtype.Bead{}
	for i := range all {
		if all[i].Status != beadtype.StatusClosed {
			byID[all[i].ID] = &all[i]
		}
	}
	level := map[string]int{}
	for id, b := range byID {
		if !Computed(b) {
			level[id] = b.Priority // as filed, or as a person set it
			continue
		}
		goal := GoalOf(b)
		if p, ok := byID[b.Parent]; goal == "" && ok && p.Type == "epic" {
			goal = GoalOf(p)
		}
		level[id] = Level(Urgent(b), b.Type == "bug", goal, goals, mainRed)
	}
	// Each open bead passes its level to the beads it waits on, until
	// nothing improves: levels only go down, so a cycle ends too.
	for changed := true; changed; {
		changed = false
		for _, b := range byID {
			for _, d := range b.Dependencies {
				if d.Type != "blocks" || d.DependsOn == b.ID || d.DependsOn == b.Parent {
					continue
				}
				dep, ok := byID[d.DependsOn]
				if !ok || !Computed(dep) || level[b.ID] >= level[dep.ID] {
					continue
				}
				level[dep.ID], changed = level[b.ID], true
			}
		}
	}
	out := map[string]int{}
	for id, b := range byID {
		if Computed(b) {
			out[id] = level[id]
		}
	}
	return out
}

// Relevel is the beads of all whose stored priority differs from the one
// Levels computes, with the priority to write.
func Relevel(all []beadtype.Bead, goals Goals, mainRed bool) map[string]int {
	levels := Levels(all, goals, mainRed)
	out := map[string]int{}
	for i := range all {
		if p, ok := levels[all[i].ID]; ok && p != all[i].Priority {
			out[all[i].ID] = p
		}
	}
	return out
}
