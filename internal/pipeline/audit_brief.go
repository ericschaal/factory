package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// AuditBrief tells the auditor which merges to read and which proposals to avoid repeating.
func AuditBrief(repo, branch string, last LastAudit, head string, own []beadtype.Bead) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Audit %s\n\n", repo)
	if last.Commit != "" {
		fmt.Fprintf(&b, "Read what merged on %s from %s to %s: `git log --first-parent %s..%s`.\n",
			branch, last.Commit, head, last.Commit, head)
	} else {
		fmt.Fprintf(&b, "This is the first audit. Read the last %d merges on %s, up to %s: `git log --first-parent -%d %s`.\n",
			AuditMerges, branch, head, AuditMerges, head)
	}
	fmt.Fprintf(&b, "\nReturn at most %d findings.\n", AuditMax)
	if len(own) > 0 {
		b.WriteString("\n## Proposals filed before\n\nDo not propose these again unless the code shows they came back.\n\n")
		for _, o := range own {
			fmt.Fprintf(&b, "- %s (%s): %s\n", o.ID, o.Status, o.Title)
		}
	}
	return b.String()
}
