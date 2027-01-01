package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// FiledDiscovered tracks discovered bead titles that already map to a bead ID,
// from earlier implement rounds of the source bead, from non-closed repository
// beads, or from closed repository beads linked to the source bead.
type FiledDiscovered struct {
	known map[string]string
	have  map[string]string
}

// NewFiledDiscovered builds a case-insensitive title index for source bead
// from using all (the repository's beads in every status) and known (the
// titles filed in earlier rounds of from). Non-closed repository beads match
// across sources; closed repository beads match only when linked to from by a
// discovered-from dependency. When matching repository titles collide, the
// last matching bead in list order wins; an earlier-round entry in known
// always takes precedence over all.
func NewFiledDiscovered(from string, all []beadtype.Bead, known map[string]string) *FiledDiscovered {
	f := &FiledDiscovered{
		known: make(map[string]string, len(known)),
		have:  make(map[string]string, len(all)),
	}
	for title, id := range known {
		f.known[strings.ToLower(title)] = id
	}
	for _, b := range all {
		if b.Status == beadtype.StatusClosed && !discoveredFrom(b, from) {
			continue
		}
		f.have[strings.ToLower(b.Title)] = b.ID
	}
	return f
}

func discoveredFrom(b beadtype.Bead, from string) bool {
	if from == "" {
		return false
	}
	return slices.ContainsFunc(b.Dependencies, func(d beadtype.Dep) bool {
		return d.Type == "discovered-from" && d.DependsOn == from
	})
}

// Lookup returns the existing bead ID for title if an earlier round, a
// repository bead, or a bead recorded during this run already matches it.
func (f *FiledDiscovered) Lookup(title string) (string, bool) {
	if f == nil {
		return "", false
	}
	key := strings.ToLower(title)
	if id, ok := f.known[key]; ok {
		return id, true
	}
	id, ok := f.have[key]
	return id, ok
}

// Record stores the ID of a discovered bead filed under title so subsequent
// lookups in the same run reuse it.
func (f *FiledDiscovered) Record(title, id string) {
	if f.have == nil {
		f.have = map[string]string{}
	}
	f.have[strings.ToLower(title)] = id
}

// DiscoveredSpec builds the bead spec to file for a discovered item reported
// while implementing bead from.
func DiscoveredSpec(from string, s contract.BeadSpec) beadtype.Spec {
	var acc strings.Builder
	for _, c := range s.Criteria {
		fmt.Fprintf(&acc, "- [ ] %s\n", c)
	}
	return beadtype.Spec{
		Source:      beadtype.FollowUp,
		Title:       s.Title,
		Type:        s.Type,
		Priority:    s.Priority,
		Description: s.Description,
		Acceptance:  acc.String(),
		Design:      s.Design,
		Deps:        []string{beadtype.DiscoveredFrom(from)},
	}
}
