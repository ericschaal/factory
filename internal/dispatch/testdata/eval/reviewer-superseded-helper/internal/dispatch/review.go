package dispatch

// Cut to the part that matters: the brief's CI line.

func (j *reviewJob) brief(r *Repo, pr *github.PR) contract.ReviewIn {
	return contract.ReviewIn{
		Bead:   j.bead,
		PR:     pr.Number,
		Head:   pr.Head,
		Round:  j.round,
		Checks: pipeline.CheckNames(pr.Checks),
		Diff:   j.diffPath,
	}
}
