package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// ---- leftover branches ----

// LeftoverBranches picks, from the local branch names, the beads whose
// bead/<id> branch to clean up: a closed bead's branch, left behind when the
// cleanup on drop or merge failed. status holds the status of each bead that
// could be read; a bead not in it is kept.
func LeftoverBranches(branches []string, status map[string]string) []string {
	var out []string
	for _, br := range branches {
		id, ok := strings.CutPrefix(br, "bead/")
		if ok && id != "" && status[id] == beadtype.StatusClosed {
			out = append(out, id)
		}
	}
	return out
}
