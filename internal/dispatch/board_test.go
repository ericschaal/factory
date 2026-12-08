package dispatch

import (
	"os"
	"path/filepath"
	"slices"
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

func TestBoardDepsWithFakeBD(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	// Fake bd: list returns open and closed beads with list-format deps; show
	// returns full text without list-format depends_on_id so the test proves
	// BoardRepo reads links from list, not show.
	script := `#!/bin/sh
case "$1" in
  list)
    cat <<'JSON'
[
  {"id":"b-done","title":"Done","issue_type":"task","status":"closed","priority":2,"updated_at":"2026-12-08T10:00:00Z"},
  {"id":"b-1","title":"First","issue_type":"task","status":"open","priority":2,"labels":["ready","size:s"],"created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z","dependencies":[{"depends_on_id":"b-done","type":"blocks"}]},
  {"id":"b-2","title":"Second","issue_type":"task","status":"open","priority":1,"labels":["ready","size:s"],"created_at":"2026-12-08T09:00:00Z","updated_at":"2026-12-08T09:00:00Z","dependencies":[{"depends_on_id":"b-1","type":"blocks"}]}
]
JSON
    ;;
  show)
    case "$2" in
      b-1) echo '[{"id":"b-1","title":"First","issue_type":"task","status":"open","priority":2,"labels":["ready","size:s"],"acceptance_criteria":"- [ ] ok","design":"x.go. Out of scope: y.","created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z"}]' ;;
      b-2) echo '[{"id":"b-2","title":"Second","issue_type":"task","status":"open","priority":1,"labels":["ready","size:s"],"acceptance_criteria":"- [ ] ok","design":"x.go. Out of scope: y.","created_at":"2026-12-08T09:00:00Z","updated_at":"2026-12-08T09:00:00Z"}]' ;;
      *) exit 1 ;;
    esac
    ;;
  comments)
    echo '[]'
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := &Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}}
	board := BoardRepo(repo)

	got, err := board.Beads(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]pipeline.BoardBead{}
	for _, b := range got {
		byID[b.ID] = b
	}
	b1, b2 := byID["b-1"], byID["b-2"]
	if !b1.Next || b1.Rank != 1 || len(b1.WaitsOn) != 0 || !slices.Equal(b1.Unlocks, []pipeline.Ref{{ID: "b-2", Title: "Second"}}) {
		t.Errorf("b-1 = %+v", b1)
	}
	if b2.Next || b2.Rank != 2 || !slices.Equal(b2.WaitsOn, []pipeline.Ref{{ID: "b-1", Title: "First"}}) || len(b2.Unlocks) != 0 {
		t.Errorf("b-2 = %+v", b2)
	}

	d1, err := board.Bead(t.Context(), "b-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(d1.WaitsOn) != 0 || !slices.Equal(d1.Unlocks, []pipeline.Ref{{ID: "b-2", Title: "Second"}}) {
		t.Errorf("detail b-1 links = waitsOn:%+v unlocks:%+v", d1.WaitsOn, d1.Unlocks)
	}
	d2, err := board.Bead(t.Context(), "b-2")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d2.WaitsOn, []pipeline.Ref{{ID: "b-1", Title: "First"}}) || len(d2.Unlocks) != 0 {
		t.Errorf("detail b-2 links = waitsOn:%+v unlocks:%+v", d2.WaitsOn, d2.Unlocks)
	}
}

func TestE2EBoardDeps(t *testing.T) {
	h := newHarness(t, 1, false)
	board := BoardRepo(h.r)
	file := func(title string, prio int, deps ...string) string {
		t.Helper()
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{
			Title: title, Type: "task", Description: "why", Acceptance: "- [ ] ok",
			Design: "x.go. Out of scope: y.", Priority: prio, Labels: []string{beads.Ready, "size:s"}, Deps: deps,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	done := file("Done blocker", 2)
	if err := h.bd.Close(h.ctx, done, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	first := file("First", 2, done)
	second := file("Second", 1, first)

	bs, err := board.Beads(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]pipeline.BoardBead{}
	for _, b := range bs {
		byID[b.ID] = b
	}
	if b := byID[first]; !b.Next || len(b.WaitsOn) != 0 || !slices.Equal(b.Unlocks, []pipeline.Ref{{ID: second, Title: "Second"}}) {
		t.Errorf("first = %+v", b)
	}
	if b := byID[second]; b.Next || !slices.Equal(b.WaitsOn, []pipeline.Ref{{ID: first, Title: "First"}}) || len(b.Unlocks) != 0 {
		t.Errorf("second = %+v", b)
	}
	d, err := board.Bead(h.ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.WaitsOn, []pipeline.Ref{{ID: first, Title: "First"}}) || len(d.Unlocks) != 0 {
		t.Errorf("detail second = waitsOn:%+v unlocks:%+v", d.WaitsOn, d.Unlocks)
	}
}
