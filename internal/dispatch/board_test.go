package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// The board shows a waiting bead's question with its options, and answers
// it with an option or the lead's words, refusing an answer to an older
// question.
func TestE2EBoardAnswersAQuestion(t *testing.T) {
	h := newHarness(t, 1, false)
	board := BoardRepo(h.r)
	ask := func(id string, s pipeline.State) string {
		t.Helper()
		q := &contract.Question{Proposal: "I'll keep v1.", Ask: "Keep v1?", Pick: "A", Why: "old clients use it.",
			Options: []contract.Option{{Choice: "Keep v1", Consequence: "old clients work"}, {Choice: "Drop v1", Consequence: "smaller API"}}}
		w := runrec.Write{Run: "r-" + id, Mode: "new", Outcome: beads.NeedsHuman, Started: time.Now(), Ended: time.Now(), Question: q}
		if err := h.d.commit(h.ctx, h.r, id, "r", s, &w, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
			t.Fatal(err)
		}
		return w.Question.ID
	}

	t.Run("an option", func(t *testing.T) {
		id := h.bead("Option", "a.txt", "a\n")
		qid := ask(id, pipeline.State{})
		d, err := board.Bead(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Question == nil || d.Question.ID != qid || len(d.Question.Options) != 2 || len(d.History) == 0 {
			t.Fatalf("detail: %+v", d)
		}
		if _, err := board.Answer(h.ctx, id, qid, "B", ""); err != nil {
			t.Fatal(err)
		}
		b := h.show(id)
		st, _, _ := pipeline.LoadState(b)
		if b.Status != "open" || b.Has(beads.NeedsHuman) || !strings.Contains(st.Answer, "Drop v1") {
			t.Errorf("after B: status %s, labels %v, answer %q", b.Status, b.Labels, st.Answer)
		}
		if d, _ := board.Bead(h.ctx, id); d.Question != nil {
			t.Errorf("an answered question is still shown: %+v", d.Question)
		}
	})

	t.Run("words, and an older question refused", func(t *testing.T) {
		id := h.bead("Words", "b.txt", "b\n")
		old := ask(id, pipeline.State{})
		cur, _, _ := pipeline.LoadState(h.show(id))
		qid := ask(id, cur)
		if _, err := board.Answer(h.ctx, id, old, "", "Keep it."); err == nil || !strings.Contains(err.Error(), "already answered") {
			t.Fatalf("answer to the older question: %v", err)
		}
		if _, err := board.Answer(h.ctx, id, qid, "", "  "); err == nil {
			t.Fatal("an empty answer was taken")
		}
		if _, err := board.Answer(h.ctx, id, qid, "", "Keep it, and log a warning."); err != nil {
			t.Fatal(err)
		}
		if st, _, _ := pipeline.LoadState(h.show(id)); st.Answer != "Keep it, and log a warning." {
			t.Errorf("answer %q", st.Answer)
		}
	})
}
