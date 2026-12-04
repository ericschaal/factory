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

// LeftoverBranches picks, from the local branch names, the beads whose
// bead/<id> branch to clean up: a closed bead's branch with no worktree, left
// behind when the cleanup removed the worktree but failed to delete the
// branch. A bead with a worktree, by its name in worktrees, is left to
// Leftovers. status is as for Leftovers: a bead not in it is kept.
func LeftoverBranches(branches []string, worktrees map[string]bool, status map[string]string) []string {
	var out []string
	for _, br := range branches {
		id, ok := strings.CutPrefix(br, "bead/")
		if ok && id != "" && !worktrees[id] && status[id] == "closed" {
			out = append(out, id)
		}
	}
	return out
}
