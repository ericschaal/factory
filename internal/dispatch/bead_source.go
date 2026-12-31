package dispatch

import (
	"context"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/pipeline"
)

type beadLister interface {
	ListFull(ctx context.Context, status, label string) ([]beads.Bead, error)
}

// listSource lists all beads belonging to source. It queries both the source:
// label and legacy because beads filed before source labels were stamped carry
// only the older label.
func listSource(ctx context.Context, bl beadLister, source beadtype.Source, legacy string) ([]beads.Bead, error) {
	var out []beads.Bead
	seen := map[string]bool{}
	for _, label := range []string{beadtype.SourceLabel(source), legacy} {
		list, err := bl.ListFull(ctx, beads.StatusAll, label)
		if err != nil {
			return nil, err
		}
		for _, b := range list {
			if !seen[b.ID] && pipeline.SourceOf(&b) == source {
				out = append(out, b)
				seen[b.ID] = true
			}
		}
	}
	return out, nil
}
