package dispatch

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
)

func TestRenderNeedsYou(t *testing.T) {
	items := []leadItem{
		{Bead: "t-1", Title: "Split it", Action: "answer t-1", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
		{Bead: "t-2", Title: "Ship it", Action: "merge #4", Link: "https://github.com/o/r/pull/4"},
	}
	got := renderNeedsYou(items)
	for _, want := range []string{
		"Needs you\n",
		`answer t-1     t-1 "Split it": Should it be split?  https://github.com/o/r/pull/3`,
		`merge #4       t-2 "Ship it"  https://github.com/o/r/pull/4`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if got := renderNeedsYou(nil); got != "Nothing needs you\n" {
		t.Errorf("empty section = %q", got)
	}
}

func TestStatusWord(t *testing.T) {
	for _, c := range []struct {
		name string
		b    beads.Bead
		want string
	}{
		{"agent", beads.Bead{Status: "in_progress", Assignee: "factory-123", Labels: []string{beads.StageImplement}}, "working"},
		{"hand claim", beads.Bead{Status: "in_progress", Assignee: "eric", Labels: []string{beads.StageImplement}}, "held:eric"},
		{"unstarted", beads.Bead{Status: "open", Labels: []string{beads.StageImplement}}, "queued"},
		{"review slot", beads.Bead{Status: "open", Labels: []string{beads.StageReview}}, "queued"},
		{"ci", beads.Bead{Status: "open", Labels: []string{beads.StageCI}}, "waiting"},
		{"merge line", beads.Bead{Status: "open", Labels: []string{beads.StageMerge}}, "waiting"},
	} {
		if got := statusWord(&c.b); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
