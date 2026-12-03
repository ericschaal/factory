package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/beads"
)

// Stages are the stages a bead moves through once planned, in pipeline
// order.
var Stages = []string{beads.StageImplement, beads.StageCI, beads.StageReview, beads.StageChanges, beads.StageMerge}

// InPipeline reports whether stage is one of Stages.
func InPipeline(stage string) bool {
	return slices.Contains(Stages, stage)
}
