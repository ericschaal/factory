package pipeline

import (
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// StaleLabels are the labels a change of cur takes off: the ones a plan sets
// that this plan's labels do not have, and the goal cur served when the plan
// names another.
func StaleLabels(cur *beadtype.Bead, labels []string) []string {
	replaced := append(append([]string{"size:s", "size:m", beadtype.TierAdvanced}, beadtype.RiskLabels()...), coveredLabels()...)
	if GoalOf(cur) != "" && slices.ContainsFunc(labels, func(l string) bool { return strings.HasPrefix(l, GoalPrefix) }) {
		replaced = append(replaced, GoalPrefix+GoalOf(cur))
	}
	return slices.DeleteFunc(replaced, func(l string) bool { return slices.Contains(labels, l) })
}

// Change is what applying a plan's change commits on existing bead cur, which
// the plan rewrites to next (its title, description, design, acceptance
// criteria and the plan's labels), makes ready or not and gives the gate
// labels add: the status it moves to ("" for none), the labels it takes off,
// and of those the ones it takes off because the spec changed (Respec).
func Change(cur, next *beadtype.Bead, ready bool, add []string) (status string, remove, respec []string) {
	// A bead set for later that the plan makes ready leaves Later, unless
	// the lead set it aside: that one waits for them.
	if ready && cur.Status == beadtype.StatusDeferred && !cur.Has(beadtype.SetAside) {
		status = beadtype.StatusOpen
	}
	// A change ends a replan: checkPlan let only the replan's own plan
	// change the bead.
	if cur.Has(beadtype.Replan) {
		remove = append(remove, beadtype.Replan)
	}
	// The plan's gate replaces the one the bead had.
	for _, l := range cur.Labels {
		if (l == beadtype.Ready || cur.Adopts() != "" && l == beadtype.AdoptLabel(cur.Adopts())) && !slices.Contains(add, l) {
			remove = append(remove, l)
		}
	}
	respec = Respec(cur, next)
	return status, append(remove, respec...), respec
}

// Respec are the labels a change that rewrites cur to next takes off because
// the spec changed: refinement's check (Refined) and the lead's approvals,
// which were given for the old content, so the bead goes back to Shaping and
// any risk it names waits for the lead again. A change that leaves the title,
// description, design, acceptance criteria, size and risks as they were
// takes nothing off.
func Respec(cur, next *beadtype.Bead) []string {
	if !SpecChanged(cur, next) {
		return nil
	}
	var out []string
	if cur.Has(Refined) {
		out = append(out, Refined)
	}
	for _, r := range beadtype.Risks {
		if a := beadtype.ApprovedLabel(r.Name); cur.Has(a) {
			out = append(out, a)
		}
	}
	return out
}

// SpecChanged reports whether next differs from cur in what refinement
// checks and the lead approves: title, description, design, acceptance
// criteria, size and risks; priority and other labels do not count.
func SpecChanged(cur, next *beadtype.Bead) bool {
	same := func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) }
	return !same(cur.Title, next.Title) || !same(cur.Description, next.Description) || !same(cur.Design, next.Design) ||
		!same(cur.AcceptanceCriteria, next.AcceptanceCriteria) || !slices.Equal(specLabels(cur), specLabels(next))
}

// specLabels are the size and risk labels of b, in a fixed order.
func specLabels(b *beadtype.Bead) []string {
	return slices.DeleteFunc(append([]string{"size:s", "size:m"}, beadtype.RiskLabels()...), func(l string) bool { return !b.Has(l) })
}

// coveredLabels are the labels that mark each risk covered by a goal.
func coveredLabels() []string {
	var out []string
	for _, r := range beadtype.Risks {
		out = append(out, beadtype.CoveredLabel(r.Name))
	}
	return out
}
