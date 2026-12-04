package pipeline

import "strings"

// ---- leftover worktrees ----

// BeadWorktree reports whether a worktree entry, by its folder's name, is a
// bead's own: a review run's (review-<id>) is not.
func BeadWorktree(name string) bool {
	return !strings.HasPrefix(name, "review-")
}

// Leftovers picks, from the worktree entries' names, those to clean up: a
// bead's worktree whose bead is closed. The cleanup on drop and merge may
// have failed, and this is its retry. status holds the status of each bead
// that could be read; an entry whose bead is not in it is kept.
func Leftovers(entries []string, status map[string]string) []string {
	var out []string
	for _, e := range entries {
		if BeadWorktree(e) && status[e] == "closed" {
			out = append(out, e)
		}
	}
	return out
}
