package pipeline

import (
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/events"
)

// Outcomes counts distinct delivered beads and first verdicts in the window.
// Only a bead's first review ever can contribute to first-pass acceptance.
type Outcomes struct {
	Merged    int `json:"merged"`
	Escapes   int `json:"escapes"`
	Escalated int `json:"escalated"`
	Reviewed  int `json:"reviewed"`
	Accepted  int `json:"accepted"`
}

func DeliveryOutcomes(evs []events.Event, since, until time.Time) Outcomes {
	var out Outcomes
	merged, reviewed := map[string]bool{}, map[string]bool{}
	for _, e := range evs {
		if e.Bead == "" || !e.Time.Before(until) {
			continue
		}
		id := e.Repo + "\x00" + e.Bead
		in := !e.Time.Before(since)
		switch e.Event {
		case events.ReviewVerdict:
			if in && !reviewed[id] {
				out.Reviewed++
				if strings.HasPrefix(e.Detail, "merge") {
					out.Accepted++
				}
			}
			reviewed[id] = true
		case events.PRMerged:
			if in && !merged[id] {
				out.Merged++
			}
			merged[id] = true
		case events.BugEscaped:
			if in {
				out.Escapes++
			}
		case events.Escalated:
			if in {
				out.Escalated++
			}
		}
	}
	return out
}
