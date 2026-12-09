package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// StaleLabels are the labels a groom takes off: the ones a plan sets that
// this plan's labels do not have.
func StaleLabels(labels []string) []string {
	replaced := append([]string{"size:s", "size:m", beadtype.TierAdvanced}, beadtype.RiskLabels()...)
	return slices.DeleteFunc(replaced, func(l string) bool { return slices.Contains(labels, l) })
}

// Groom is what the commit after a groom changes on existing bead cur, which
// the plan makes ready or not and gives the gate labels add: the status it
// moves to ("" for none) and the labels it takes off.
func Groom(cur *beadtype.Bead, ready bool, add []string) (status string, remove []string) {
	// A bead set for later that the plan makes ready leaves Later.
	if ready && cur.Status == beadtype.StatusDeferred {
		status = beadtype.StatusOpen
	}
	// A groom ends a replan: checkPlan let only the replan's own plan
	// groom the bead.
	if cur.Has(beadtype.Replan) {
		remove = append(remove, beadtype.Replan)
	}
	// The plan's gate replaces the one the bead had.
	for _, l := range cur.Labels {
		if (l == beadtype.Ready || cur.Adopts() != "" && l == beadtype.AdoptLabel(cur.Adopts())) && !slices.Contains(add, l) {
			remove = append(remove, l)
		}
	}
	return status, remove
}
