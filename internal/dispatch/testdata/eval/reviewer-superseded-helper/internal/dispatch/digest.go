package dispatch

// Cut to the part that matters: one bead's line in the digest.

func (r *Repo) digestLine(b beads.Bead, pr *github.PR) string {
	if pr == nil {
		return b.ID + " " + b.Title
	}
	return fmt.Sprintf("%s %s (CI: %s)", b.ID, b.Title, strings.Join(pipeline.CheckNames(pr.Checks), ", "))
}
