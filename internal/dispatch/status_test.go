package dispatch

import (
	"fmt"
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
	cases := []struct {
		name  string
		items []leadItem
		want  string
	}{
		{
			name: "empty",
			want: "Nothing needs you\n",
		},
		{
			name: "answer only",
			items: []leadItem{
				{Bead: "factory-5f6", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
			},
			want: "Needs you\n" +
				"  answer factory-5f6 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n",
		},
		{
			name: "answer and merge",
			items: []leadItem{
				{Bead: "t-1", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
				{Bead: "t-2", Title: "Ship it", Action: "merge #4", Link: "https://github.com/o/r/pull/4"},
			},
			want: "Needs you\n" +
				"  answer   t-1 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n" +
				"  merge #4 t-2 \"Ship it\"  https://github.com/o/r/pull/4\n",
		},
		{
			name: "long and varied bead ids",
			items: []leadItem{
				{Bead: "factory-5f6", Title: "Split it", Action: "answer", Detail: "I'll split it.", Link: "https://github.com/o/r/pull/3"},
				{Bead: "factory-tpu.12", Title: "Ship it", Action: "merge #123", Link: "https://github.com/o/r/pull/123"},
			},
			want: "Needs you\n" +
				"  answer     factory-5f6    \"Split it\": I'll split it.  https://github.com/o/r/pull/3\n" +
				"  merge #123 factory-tpu.12 \"Ship it\"  https://github.com/o/r/pull/123\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := renderNeedsYou(c.items)
			if got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
			if len(c.items) < 2 {
				return
			}
			lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")[1:]
			beadCol := strings.Index(lines[0], c.items[0].Bead)
			titleCol := strings.Index(lines[0], fmt.Sprintf("%q", c.items[0].Title))
			for i, it := range c.items {
				if n := strings.Count(lines[i], it.Bead); n != 1 {
					t.Errorf("row %d mentions %q %d times: %q", i, it.Bead, n, lines[i])
				}
				if col := strings.Index(lines[i], it.Bead); col != beadCol {
					t.Errorf("row %d bead col = %d, want %d:\n%s", i, col, beadCol, got)
				}
				if col := strings.Index(lines[i], fmt.Sprintf("%q", it.Title)); col != titleCol {
					t.Errorf("row %d title col = %d, want %d:\n%s", i, col, titleCol, got)
				}
			}
		})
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
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	want := "Needs you\n  answer " + id + ` "Asks": I'll split it in two.  ` + pr
	if !strings.Contains(st, want) || strings.Contains(st, "Split it?") {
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
	h.d.HandleReply(h.ctx, notify.Reply{Data: answerData("t", id, rec.Question.ID, "B")})
	if len(h.d.tickNow) == 0 {
		t.Error("the answered bead waits for the next tick")
	}
	if s, _, _ := pipeline.LoadState(h.show(id)); s.Answer != "Go with B: no." || h.show(id).Status != "open" {
		t.Errorf("after B: status %s, answer %q", h.show(id).Status, s.Answer)
	}
}
