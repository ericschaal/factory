package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

// WaitingApproval returns the labels of the checks at an open PR's head that
// wait for someone to approve their environment deployment, for a bead at
// stage ci or merge, and nil otherwise. Only the lead's approval moves them.
func WaitingApproval(v View) []string {
	if s := v.Bead.Stage(); (s != beadtype.StageCI && s != beadtype.StageMerge) || v.PR == nil || v.PR.State != ghtype.PROpen {
		return nil
	}
	var labels []string
	for _, c := range v.CI.Pending {
		if c.AwaitingApproval() {
			labels = append(labels, c.Label())
		}
	}
	return labels
}

// WaitingApprovalLine is the line that tells the lead which checks
// (WaitingApproval) wait for their approval.
func WaitingApprovalLine(checks []string) string {
	return fmt.Sprintf("Its checks wait for you to approve their environment deployment: %s.", strings.Join(checks, ", "))
}
