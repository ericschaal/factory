package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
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

// A needs-human bead is listed with the first line of its question and its PR.
func TestE2EStatusNeedsYouAnswer(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Asks", "a.txt", "a\n")
	pr := "https://github.com/o/r/pull/9"
	rec := runrec.Write{Run: "r1", Mode: "new", Outcome: "needs-human", PR: pr,
		Started: time.Now(), Ended: time.Now(),
		Question: contract.NewQuestion("Split it?", "A, because small", "yes: two PRs", "no: one PR")}
	if err := h.bd.Comment(h.ctx, id, "r1", rec.String()); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "r1", beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Repos)
	want := "Needs you\n  answer " + id
	if !strings.Contains(st, want) || !strings.Contains(st, ": Split it?  "+pr) || strings.Contains(st, "question:") {
		t.Fatalf("status = \n%s", st)
	}
	if _, rest, _ := strings.Cut(st, "\n\nt\n"); strings.Contains(rest, id) {
		t.Errorf("bead listed outside the section:\n%s", st)
	}
}
