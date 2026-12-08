package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// AllowWorkflows is the bead label that lets a run's change touch .github/.
const AllowWorkflows = beadtype.AllowWorkflows

// GuardWorkflows returns the files under .github/ in touched, the files a
// PR changes, unless the bead's labels allow it: workflows run with the
// repository's secrets on GitHub, so a change to them is the lead's to allow.
func GuardWorkflows(touched, labels []string) []string {
	if slices.Contains(labels, AllowWorkflows) {
		return nil
	}
	var out []string
	for _, f := range touched {
		if f == ".github" || strings.HasPrefix(f, ".github/") {
			out = append(out, f)
		}
	}
	return out
}

// WorkflowQuestion asks the lead about a change to files under .github/
// that GuardWorkflows held back.
func WorkflowQuestion(files []string) *contract.Question {
	shown := files
	if len(shown) > 5 {
		shown = append(slices.Clone(shown[:5]), fmt.Sprintf("and %d more", len(files)-5))
	}
	return &contract.Question{
		Proposal: "The change edits the repository's CI workflows, which run with its secrets. I'll take those edits out and hand the rest over.",
		Ask:      "The run's commits change " + strings.Join(shown, ", ") + ", and the bead was not queued as one that changes CI workflows. Nothing was pushed.",
		Options: []contract.Option{
			{Choice: "Take the workflow edits out", Consequence: "the next run reverts them and hands over the rest."},
			{Choice: "Allow them", Consequence: "the bead is marked as changing CI workflows, and the next run hands the change over as it is.", Grant: AllowWorkflows},
		},
		Pick: "A",
		Why:  "a workflow change is rarely what a bead is for, and it runs with the repository's secrets.",
	}
}
