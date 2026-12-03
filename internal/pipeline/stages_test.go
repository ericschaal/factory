package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads"
)

func TestInPipeline(t *testing.T) {
	cases := []struct {
		name  string
		stage string
		want  bool
	}{
		{"implement", beads.StageImplement, true},
		{"ci", beads.StageCI, true},
		{"review", beads.StageReview, true},
		{"changes", beads.StageChanges, true},
		{"merge", beads.StageMerge, true},
		{"empty", "", false},
		{"unknown", "shipped", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := InPipeline(c.stage); got != c.want {
				t.Errorf("InPipeline(%q) = %v, want %v", c.stage, got, c.want)
			}
		})
	}
}
