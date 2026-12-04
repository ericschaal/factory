package pipeline

import "github.com/ericschaal/factory/internal/beads/beadtype"

// EpicReason is the close reason of an epic every child of which is closed.
const EpicReason = "Every child closed"

// EpicDone says whether epic, with children kids as read just now, is to be
// closed: it is an open epic and it has children, all of them closed,
// merged, dropped or otherwise. An epic with no children yet is still being
// planned; a drop-requested epic is left to the drop.
func EpicDone(epic *beadtype.Bead, kids []beadtype.Bead) bool {
	if epic.Type != "epic" || epic.Status != "open" || epic.Has(beadtype.DropRequested) || len(kids) == 0 {
		return false
	}
	for _, k := range kids {
		if k.Status != "closed" {
			return false
		}
	}
	return true
}
