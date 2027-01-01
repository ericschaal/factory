package pipeline

import (
	"maps"
	"slices"
	"testing"
)

func TestRefineNotice(t *testing.T) {
	for _, c := range []struct {
		name  string
		done  map[string]int
		ready []string
		line  string
		body  []string
	}{
		{
			name:  "all actions and exactly three ready",
			done:  map[string]int{"ready": 3, "update": 2, "rate": 1, "plan": 4, "defer": 5, "close": 6, "idea": 7},
			ready: []string{"C (b-3)", "A (b-1)", "B (b-2)"},
			line:  "3 made ready, 2 updated, 1 rated, 4 sent to the planner, 5 deferred, 6 closed, 7 new ideas.",
			body:  []string{"Ready: C (b-3)", "Ready: A (b-1)", "Ready: B (b-2)"},
		},
		{
			name:  "more than three ready",
			done:  map[string]int{"ready": 5, "close": 0},
			ready: []string{"A", "B", "C", "D", "E"},
			line:  "5 made ready.",
			body:  []string{"Ready: A", "Ready: B", "Ready: C", "Ready: and 2 more"},
		},
		{
			name: "count without ready beads",
			done: map[string]int{"idea": 1},
			line: "1 new ideas.",
		},
		{
			name:  "no positive counts",
			done:  map[string]int{"ready": 0, "plan": -1},
			ready: []string{"A"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			done := maps.Clone(c.done)
			backing := append(slices.Clone(c.ready), "sentinel")
			line, body := RefineNotice(done, backing[:len(c.ready)])
			if line != c.line || !slices.Equal(body, c.body) {
				t.Errorf("got %q, %q, want %q, %q", line, body, c.line, c.body)
			}
			if !maps.Equal(done, c.done) {
				t.Errorf("counts changed to %v", done)
			}
			if !slices.Equal(backing[:len(c.ready)], c.ready) || backing[len(c.ready)] != "sentinel" {
				t.Errorf("ready backing array changed to %q", backing)
			}
		})
	}
}
