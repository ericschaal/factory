package pipeline

import (
	"fmt"
	"time"
)

const digestListed = 3

// RepoDigest pairs a daily digest with its repository name.
type RepoDigest struct {
	Repo string
	Digest
}

// DigestNotice returns the body lines for one notice across all repositories.
func DigestNotice(ds []RepoDigest, now time.Time) []string {
	var lines, items []string
	for _, d := range ds {
		line := fmt.Sprintf("%s: %d closed", d.Repo, d.Closed)
		if usd := d.Spend.USD; usd > 0 {
			line += fmt.Sprintf(", $%.2f in tokens", usd)
			if d.Usage.Estimated > 0 {
				line += fmt.Sprintf(" ($%.2f estimated)", d.Usage.Estimated)
			}
			if d.Usage.Unknown > 0 {
				line += ", partial"
			}
		}
		if d.BeadsErr != "" {
			lines = append(lines, line+", could not read beads")
			continue
		}
		if w := len(d.Waiting); w > 0 {
			line += fmt.Sprintf(", %d waiting on you", w)
		}
		if s := len(d.Stuck); s > 0 {
			line += fmt.Sprintf(", %d stuck", s)
		}
		lines = append(lines, line)
		for _, w := range d.Waiting {
			items = append(items, fmt.Sprintf("Waiting on you %s: %s (%s)", Age(now.Sub(w.Since)), w.Title, w.ID))
		}
		for _, s := range d.Stuck {
			items = append(items, fmt.Sprintf("Stuck %s: %s (%s)", Age(now.Sub(s.Since)), s.Title, s.ID))
		}
	}
	if more := len(items) - digestListed; more > 0 {
		items = append(items[:digestListed], fmt.Sprintf("and %d more", more))
	}
	return append(lines, items...)
}
