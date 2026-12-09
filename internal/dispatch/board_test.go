package dispatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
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
	if b1.Column != pipeline.ColShaping || len(b1.WaitsOn) != 0 || !slices.Equal(b1.Unlocks, []pipeline.Ref{{ID: "b-2", Title: "Second"}}) {
		t.Errorf("b-1 = %+v", b1)
	}
	if !slices.Equal(b2.WaitsOn, []pipeline.Ref{{ID: "b-1", Title: "First"}}) || len(b2.Unlocks) != 0 {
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
	if b := byID[first]; len(b.WaitsOn) != 0 || !slices.Equal(b.Unlocks, []pipeline.Ref{{ID: second, Title: "Second"}}) {
		t.Errorf("first = %+v", b)
	}
	if b := byID[second]; !slices.Equal(b.WaitsOn, []pipeline.Ref{{ID: first, Title: "First"}}) || len(b.Unlocks) != 0 {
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

func TestBoardStaleParkedWithFakeBD(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	updates := filepath.Join(dir, "updates.log")
	staleAt := time.Now().UTC().Add(-15 * 24 * time.Hour).Format(time.RFC3339)
	freshAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	// Fake bd: list omits description (--brief); show returns full description
	// for stale beads so the test proves BoardRepo reads them in full for Seen.
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
  list)
    cat <<'JSON'
[
  {"id":"b-stale","title":"Old follow-up","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"},
  {"id":"b-race","title":"Raced follow-up","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"},
  {"id":"b-fresh","title":"Recent parked","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}
]
JSON
    ;;
  show)
    case "$2" in
      b-stale)
        if [ -f %q ]; then
          echo '[{"id":"b-stale","title":"Old follow-up (edited)","description":"full body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}]'
        else
          echo '[{"id":"b-stale","title":"Old follow-up","description":"full body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}]'
        fi
        ;;
      b-race)
        echo '[{"id":"b-race","title":"Raced follow-up","description":"raced body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}]'
        ;;
      b-fresh)
        echo '[{"id":"b-fresh","title":"Recent parked","description":"fresh body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}]'
        ;;
      *) exit 1 ;;
    esac
    ;;
  update)
    printf '%%s\n' "$*" >> %q
    if [ "$2" = "b-race" ]; then
      exit 13
    fi
    ;;
  *)
    exit 1
    ;;
esac
`, staleAt, staleAt, freshAt, filepath.Join(dir, "edited"), staleAt, staleAt, staleAt, freshAt, updates)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := &Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "app")}
	board := BoardRepo(repo)

	got, err := board.Beads(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]pipeline.BoardBead{}
	for _, b := range got {
		byID[b.ID] = b
	}
	if b := byID["b-stale"]; !b.StaleParked || b.Seen == "" || b.Owner != pipeline.OwnerParked {
		t.Fatalf("b-stale = %+v, want StaleParked with Seen", b)
	}
	// Every bead in Later may be queued, so it too is read in full for Seen.
	if b := byID["b-fresh"]; b.StaleParked || !b.CanQueue || b.Seen == "" || b.Owner != pipeline.OwnerParked {
		t.Fatalf("b-fresh = %+v, want non-stale parked, with Queue it and Seen", b)
	}

	// Matching Seen drops with status/assignee guards and logs drop.requested.
	if _, err := board.Drop(t.Context(), "b-stale", byID["b-stale"].Seen); err != nil {
		t.Fatalf("Drop matching seen: %v", err)
	}
	raw, err := os.ReadFile(updates)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(raw))
	for _, want := range []string{"update b-stale", "--if-assignee ", "--if-status deferred", "--status deferred", "--add-label drop-requested"} {
		if !strings.Contains(line, want) {
			t.Errorf("update call %q lacks %q", line, want)
		}
	}
	evs, err := events.Read(events.Path(dir))
	if err != nil || len(evs) != 1 || evs[0].Bead != "b-stale" || evs[0].Event != events.DropRequested {
		t.Errorf("events = %+v, %v", evs, err)
	}

	// A bead edited after the board loaded is refused with ErrStale and not updated.
	if err := os.WriteFile(filepath.Join(dir, "edited"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := board.Drop(t.Context(), "b-stale", byID["b-stale"].Seen); !errors.Is(err, pipeline.ErrStale) {
		t.Errorf("Drop edited bead: err = %v, want ErrStale", err)
	}
	rawAfter, _ := os.ReadFile(updates)
	if string(rawAfter) != string(raw) {
		t.Errorf("edited bead triggered an update: %q", string(rawAfter))
	}

	// A guard mismatch (exit 13) during update also reports ErrStale.
	if _, err := board.Drop(t.Context(), "b-race", byID["b-race"].Seen); !errors.Is(err, pipeline.ErrStale) {
		t.Errorf("Drop raced bead: err = %v, want ErrStale", err)
	}
}

func TestE2EDropSeen(t *testing.T) {
	h := newHarness(t, 1, false)
	board := BoardRepo(h.r)
	fileDeferred := func(title string) string {
		t.Helper()
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{
			Title: title, Type: "task", Description: "follow-up", Status: beads.StatusDeferred, Priority: 3,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	keep := fileDeferred("Changed parked bead")
	drop := fileDeferred("Untouched parked bead")
	seenKeep := pipeline.Hash(h.show(keep))
	seenDrop := pipeline.Hash(h.show(drop))

	// Edit keep after the board loaded it.
	if err := h.bd.Update(h.ctx, keep, "eric", beads.Update{Text: &beads.Text{Title: "Changed parked bead (edited)", Description: "follow-up", Priority: 3}}); err != nil {
		t.Fatal(err)
	}
	if _, err := board.Drop(h.ctx, keep, seenKeep); !errors.Is(err, pipeline.ErrStale) {
		t.Fatalf("Drop on edited bead: err = %v, want ErrStale", err)
	}
	if b := h.show(keep); b.Has(beads.DropRequested) {
		t.Errorf("edited bead got drop-requested: %v", b.Labels)
	}

	// Unchanged bead drops and closes on the next tick.
	if _, err := board.Drop(h.ctx, drop, seenDrop); err != nil {
		t.Fatalf("Drop on unchanged bead: %v", err)
	}
	if b := h.show(drop); !b.Has(beads.DropRequested) {
		t.Fatalf("unchanged bead missing drop-requested: %v", b.Labels)
	}
	h.tick()
	if b := h.show(drop); b.Status != beads.StatusClosed || pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedDropped {
		t.Errorf("after tick: status %s, close reason %q; want dropped", b.Status, b.CloseReason)
	}
	if b := h.show(keep); b.Status != beads.StatusDeferred {
		t.Errorf("edited bead status = %s, want deferred", b.Status)
	}
}

// The lead's Not now on a shaped bead with a risk, then Queue it from Later,
// through the board: Queue it allows the risk, and the bead is queued with
// nothing set aside.
func TestE2EBoardLaterThenQueue(t *testing.T) {
	h := newHarness(t, 0, false)
	board := BoardRepo(h.r)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Title: "Risky", Type: "task", Description: "why", Acceptance: "- [ ] ok",
		Design: "x.go. Out of scope: y.", Priority: 2, Labels: []string{beads.Ready, "size:s", pipeline.Refined, beadtype.RiskLabel("security")}})
	if err != nil {
		t.Fatal(err)
	}
	find := func() pipeline.BoardBead {
		t.Helper()
		bs, err := board.Beads(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bs {
			if b.ID == id {
				return b
			}
		}
		t.Fatalf("%s not on the board", id)
		return pipeline.BoardBead{}
	}
	if b := find(); b.Column != pipeline.ColNeedsYou || len(b.ToApprove) != 1 || !b.CanLater {
		t.Fatalf("shaped with a risk: %+v", b)
	}
	if _, err := board.Park(h.ctx, id, find().Seen); err != nil {
		t.Fatal(err)
	}
	b := find()
	if b.Column != pipeline.ColLater || !b.CanQueue || b.CanLater {
		t.Fatalf("after not now: %+v", b)
	}
	if _, err := board.Select(h.ctx, id, b.Seen); err != nil {
		t.Fatal(err)
	}
	if b := find(); b.Column != pipeline.ColQueued {
		t.Errorf("after queue it: %+v", b)
	}
	if x := h.show(id); x.Has(beads.SetAside) || !x.Has(beadtype.RiskLabel("security")) || x.Status != beads.StatusOpen {
		t.Errorf("queued bead: %s %v; want open, its risk allowed, nothing set aside", x.Status, x.Labels)
	}
}

// Bead reads the bead, the bead list and its comments at once, and fails
// when any one of them does.
func TestBoardBeadReadsConcurrently(t *testing.T) {
	const pause = 400 * time.Millisecond
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	// Fake bd: every call sleeps; the call named in $FAIL exits 1.
	script := `#!/bin/sh
sleep 0.4
[ "$1" = "$FAIL" ] && exit 1
case "$1" in
  list) echo '[{"id":"b-1","title":"First","issue_type":"task","status":"open","priority":2,"updated_at":"2026-12-08T08:00:00Z"},{"id":"b-2","title":"Child","issue_type":"task","status":"closed","parent":"b-1","priority":2,"updated_at":"2026-12-08T08:00:00Z"}]' ;;
  show) echo '[{"id":"b-1","title":"First","issue_type":"task","status":"open","priority":2,"created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z"}]' ;;
  comments) echo '[{"id":1,"issue_id":"b-1","author":"eric","text":"hello","created_at":"2026-12-08T08:00:00Z"}]' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	board := BoardRepo(&Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}})

	t.Run("together", func(t *testing.T) {
		t.Setenv("FAIL", "")
		start := time.Now()
		d, err := board.Bead(t.Context(), "b-1")
		took := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		if took >= 2*pause {
			t.Errorf("Bead took %v, more than one bd call (%v)", took, pause)
		}
		if !slices.Equal(d.Children, []pipeline.Ref{{ID: "b-2", Title: "Child"}}) || len(d.History) != 1 {
			t.Errorf("detail: children %+v, history %+v", d.Children, d.History)
		}
	})
	for _, call := range []string{"show", "list", "comments"} {
		t.Run(call+" fails", func(t *testing.T) {
			t.Setenv("FAIL", call)
			if _, err := board.Bead(t.Context(), "b-1"); err == nil {
				t.Errorf("no error when bd %s fails", call)
			}
		})
	}
}
