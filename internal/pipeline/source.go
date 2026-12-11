package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

const (
	ActorDispatcher = "factory-dispatcher"
	ActorRefine     = "factory-refine"
	ActorRetro      = "factory-retro"
	ActorAudit      = "factory-audit"

	// Earlier beads used these labels before sources were stamped at filing.
	RetroLabel = "retro"
	AuditLabel = "audit"
)

func SourceOf(b *beadtype.Bead) beadtype.Source {
	for _, l := range b.Labels {
		if name, ok := strings.CutPrefix(l, beadtype.SourcePrefix); ok {
			source := beadtype.Source(name)
			if source.Known() {
				return source
			}
			return ""
		}
	}
	switch {
	case b.CreatedBy == ActorRefine:
		return beadtype.Refine
	case b.CreatedBy == ActorRetro || b.Has(RetroLabel):
		return beadtype.Retro
	case b.CreatedBy == ActorAudit || b.Has(AuditLabel):
		return beadtype.Audit
	}
	for _, dep := range b.Dependencies {
		if dep.Type == "discovered-from" {
			return beadtype.FollowUp
		}
	}
	if b.CreatedBy != "" && b.CreatedBy != ActorDispatcher {
		return beadtype.ByHand
	}
	return ""
}
