package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Dispatchable reports whether the dispatcher works on the bead: its stage
// is in the pipeline. A Backlog bead has none until the lead selects it.
func Dispatchable(b *beadtype.Bead) bool { return beadtype.InPipeline(b.Stage()) }

// Selectable is the stage selecting the Backlog bead b gives it
// (stage:implement, or stage:ci when it adopts a branch), or why it cannot
// be selected. The planner marks a bead ready when it meets the bar; the
// bead may have been edited by hand since, so what the bar asks of a bead
// is checked again here.
func Selectable(b *beadtype.Bead) (stage string, err error) {
	var why []string
	switch {
	case b.Type == "epic":
		return "", fmt.Errorf("it is an epic; select its beads instead")
	case b.Stage() != "":
		return "", fmt.Errorf("it is already selected (%s)", b.Stage())
	case b.Status != beadtype.StatusOpen && b.Status != beadtype.StatusDeferred:
		return "", fmt.Errorf("it is %s", b.Status)
	case b.Assignee != "":
		return "", fmt.Errorf("%s holds it", b.Assignee)
	case b.Has(beadtype.NeedsHuman):
		return "", fmt.Errorf("it waits for your answer")
	case b.Has(beadtype.DropRequested):
		return "", fmt.Errorf("it is being dropped")
	case b.Has(beadtype.Replan):
		return "", fmt.Errorf("the planner is replanning it with your answers")
	case !b.Has(beadtype.Ready):
		return "", fmt.Errorf("it is not ready: it was filed for more planning; refine it with factory plan")
	}
	if strings.TrimSpace(b.AcceptanceCriteria) == "" {
		why = append(why, "it has no acceptance criteria")
	}
	if !strings.Contains(strings.ToLower(b.Design), "out of scope") {
		why = append(why, "its design names nothing out of scope ('Out of scope: …')")
	}
	if !b.Has("size:s") && !b.Has("size:m") {
		why = append(why, "it has no size (size:s or size:m)")
	}
	if b.Type == "bug" && !strings.Contains(strings.ToLower(b.Description), "## steps to reproduce") {
		why = append(why, "a bug needs a '## Steps to Reproduce' section")
	}
	if len(why) > 0 {
		return "", fmt.Errorf("it no longer meets the bar: %s", strings.Join(why, "; "))
	}
	if b.Adopts() != "" {
		return beadtype.StageCI, nil
	}
	return beadtype.StageImplement, nil
}
