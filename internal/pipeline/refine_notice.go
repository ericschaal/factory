package pipeline

import (
	"fmt"
	"strings"
)

const refineListed = 3

// RefineNotice returns the count line and body for a refinement round.
// An empty count line means there is no notice to send.
func RefineNotice(done map[string]int, ready []string) (line string, body []string) {
	var parts []string
	for _, action := range []struct{ key, word string }{
		{"ready", "made ready"},
		{"update", "updated"},
		{"rate", "rated"},
		{"plan", "sent to the planner"},
		{"defer", "deferred"},
		{"close", "closed"},
		{"idea", "new ideas"},
	} {
		if n := done[action.key]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, action.word))
		}
	}
	if len(parts) == 0 {
		return "", nil
	}
	for _, bead := range ready[:min(len(ready), refineListed)] {
		body = append(body, "Ready: "+bead)
	}
	if more := len(ready) - refineListed; more > 0 {
		body = append(body, fmt.Sprintf("Ready: and %d more", more))
	}
	return strings.Join(parts, ", ") + ".", body
}
