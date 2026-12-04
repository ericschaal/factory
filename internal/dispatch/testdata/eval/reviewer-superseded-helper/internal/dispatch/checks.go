package dispatch

import "github.com/ericschaal/factory/internal/github"

// checkLabels names the checks on a PR, for briefs and digests.
func checkLabels(checks []github.Check) []string {
	out := make([]string, 0, len(checks))
	for _, c := range checks {
		out = append(out, c.Label())
	}
	return out
}

// failedLabels names the checks that failed, for the implementer's brief.
func failedLabels(checks []github.Check) []string {
	var out []string
	for _, c := range checks {
		if c.Failed() {
			out = append(out, c.Label())
		}
	}
	return out
}
