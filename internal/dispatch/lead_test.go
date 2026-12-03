package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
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
		{"drop requested", beads.Bead{Status: "in_progress", Assignee: "factory-123", Labels: []string{beads.StageImplement, beads.DropRequested}}, "dropping"},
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
		Question: &contract.Question{Proposal: "I'll split it in two.", Ask: "Split it?",
			Options: []contract.Option{{Choice: "yes", Consequence: "two PRs"}, {Choice: "no", Consequence: "one PR"}}, Pick: "A", Why: "small"}}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos)
	want := "Needs you\n  answer " + id
	if !strings.Contains(st, want) || !strings.Contains(st, ": I'll split it in two.  "+pr) || strings.Contains(st, "Split it?") {
		t.Fatalf("status = \n%s", st)
	}
	_, rest, ok := strings.Cut(st, "\n\n"+h.r.Name)
	if !ok {
		t.Fatalf("no %s section in status:\n%s", h.r.Name, st)
	}
	if strings.Contains(rest, id) {
		t.Errorf("bead listed outside the section:\n%s", st)
	}
	// The lead picks the other option from Tell me more; the answer spells it out.
	h.d.HandleReply(h.ctx, notify.Reply{Data: answerData("t", id, "B")})
	if s, _, _ := pipeline.LoadState(h.show(id)); s.Answer != "Go with B: no." || h.show(id).Status != "open" {
		t.Errorf("after B: status %s, answer %q", h.show(id).Status, s.Answer)
	}
}
