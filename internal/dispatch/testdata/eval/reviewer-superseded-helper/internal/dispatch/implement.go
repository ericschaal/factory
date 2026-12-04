package dispatch

// Cut to the part that matters: the failed checks in the implementer's brief.

func (j *implementJob) ciFailure(pr *github.PR) contract.CIFailure {
	return contract.CIFailure{
		Head:   pr.Head,
		Failed: failedLabels(pr.Checks),
	}
}
