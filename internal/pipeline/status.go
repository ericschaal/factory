package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// WithStatus is the beads in bs with status, in a new slice: a tick lists
// beads once and splits them by status.
func WithStatus(bs []beadtype.Bead, status string) []beadtype.Bead {
	return slices.DeleteFunc(slices.Clone(bs), func(b beadtype.Bead) bool { return b.Status != status })
}
