package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/board"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// readBeads is r's beads on the board, as one board read finds them.
func readBeads(ctx context.Context, r board.Repo) ([]pipeline.BoardBead, error) {
	b, _ := r.Read(ctx)
	return b.Beads, b.Err
}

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
		d, err := board.Bead(h.ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if d.Question == nil || d.Question.ID != qid || len(d.Question.Options) != 2 {
			t.Fatalf("detail: %+v", d)
		}
		history, err := board.Comments(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(history, func(e pipeline.Entry) bool { return e.What == "comment" }) {
			t.Fatalf("question comment missing from merged History: %+v", history)
		}
		if _, err := board.Answer(h.ctx, id, qid, "B", ""); err != nil {
			t.Fatal(err)
		}
		b := h.show(id)
		st, _, _ := pipeline.LoadState(b)
		if b.Status != "open" || b.Has(beads.NeedsHuman) || !strings.Contains(st.Answer, "Drop v1") {
			t.Errorf("after B: status %s, labels %v, answer %q", b.Status, b.Labels, st.Answer)
		}
		if d, _ := board.Bead(h.ctx, id, nil); d.Question != nil {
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

func requireBoardShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("/bin/sh"); err != nil {
		t.Skip("fake bd needs /bin/sh")
	}
}

func TestBoardDepsWithFakeBD(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	// Fake bd: list returns open and closed beads with list-format deps; show
	// returns full text without list-format depends_on_id so the test proves
	// BoardRepo reads links from list, not show.
	script := `#!/bin/sh
call=$1
case " $* " in *" --parent "*) call=children ;; esac
case "$call" in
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
  comments|children)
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
	if err := events.Open(dir, "app").Add(events.Event{Bead: "b-1", Event: events.BeadFiled, Detail: "journal entry"}); err != nil {
		t.Fatal(err)
	}
	board := BoardRepo(repo)

	got, err := readBeads(t.Context(), board)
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

	d1, err := board.Bead(t.Context(), "b-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d1.WaitsOn) != 0 || !slices.Equal(d1.Unlocks, []pipeline.Ref{{ID: "b-2", Title: "Second"}}) {
		t.Errorf("detail b-1 links = waitsOn:%+v unlocks:%+v", d1.WaitsOn, d1.Unlocks)
	}
	if len(d1.History) != 1 || d1.History[0].Detail != "journal entry" {
		t.Errorf("detail b-1 history = %+v; want persisted journal entry", d1.History)
	}
	d2, err := board.Bead(t.Context(), "b-2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d2.WaitsOn, []pipeline.Ref{{ID: "b-1", Title: "First"}}) || len(d2.Unlocks) != 0 {
		t.Errorf("detail b-2 links = waitsOn:%+v unlocks:%+v", d2.WaitsOn, d2.Unlocks)
	}
}

// A panel for a bead the board has read takes its links from that read, and
// its epic's title too unless the bead moved to another epic since; it lists
// no beads.
func TestBoardBeadFromBoardReadWithFakeBD(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	script := `#!/bin/sh
echo "$*" >> "$CALLS"
call=$1
case " $* " in *" --parent "*) call=children ;; esac
case "$call" in
  show)
    case "$2" in
      b-2) echo '[{"id":"b-2","title":"Second","issue_type":"task","status":"open","parent":"b-epic","dependencies":[{"id":"b-source","dependency_type":"discovered-from"}],"priority":1,"created_at":"2026-12-08T09:00:00Z","updated_at":"2026-12-08T09:00:00Z"}]' ;;
      b-epic) echo '[{"id":"b-epic","title":"New epic","issue_type":"epic","status":"open","priority":1,"created_at":"2026-12-08T09:00:00Z","updated_at":"2026-12-08T09:00:00Z"}]' ;;
      *) exit 1 ;;
    esac
    ;;
  comments|children) echo '[]' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	board := BoardRepo(&Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}})
	for _, c := range []struct {
		name, parent, epic string
		wantTitle          string
		readsParent        bool
	}{
		{"same epic", "b-epic", "The epic", "The epic", false},
		{"moved to another epic", "b-old", "Old epic", "New epic", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("CALLS", calls)
			seen := &pipeline.BoardBead{
				ID: "b-2", Parent: c.parent, Epic: c.epic,
				From:           &pipeline.Ref{ID: "b-source", Title: "Source bead"},
				FromPR:         "https://github.com/acme/project/pull/349",
				FromPRSource:   "origin",
				FromOriginRead: true,
				WaitsOn:        []pipeline.Ref{{ID: "b-1", Title: "First"}},
				Unlocks:        []pipeline.Ref{{ID: "b-3", Title: "Third"}},
			}
			d, err := board.Bead(t.Context(), "b-2", seen)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(d.WaitsOn, seen.WaitsOn) || !slices.Equal(d.Unlocks, seen.Unlocks) {
				t.Errorf("links = waitsOn:%+v unlocks:%+v; want the board's", d.WaitsOn, d.Unlocks)
			}
			if d.Source != "follow-up" || d.From == nil || *d.From != *seen.From || d.FromPR != seen.FromPR {
				t.Errorf("source = (%q, %+v, %q); want follow-up with the board's origin", d.Source, d.From, d.FromPR)
			}
			if d.Parent == nil || *d.Parent != (pipeline.Ref{ID: "b-epic", Title: c.wantTitle}) {
				t.Errorf("parent = %+v; want b-epic titled %q", d.Parent, c.wantTitle)
			}
			out, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			readParent := false
			for _, call := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if strings.HasPrefix(call, "list") && !strings.Contains(call, "--parent") {
					t.Errorf("bd %s; want no listing", call)
				}
				readParent = readParent || strings.HasPrefix(call, "show b-epic")
			}
			if readParent != c.readsParent {
				t.Errorf("read the parent: %v; want %v", readParent, c.readsParent)
			}
		})
	}
}

func TestBoardBeadReadOrderAndParentLookupWithFakeBD(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$CALLS"
call=$1
case " $* " in *" --parent "*) call=children ;; esac
case "$call" in
  list)
    printf '%s\n' "${OPEN_JSON:-[]}"
    ;;
  children)
    cat <<'JSON'
[
  {"id":"b-custom","title":"Custom child","issue_type":"task","status":"in_review","parent":"b-2","priority":2},
  {"id":"b-z","title":"Closed child","issue_type":"task","status":"closed","parent":"b-2","priority":2},
  {"id":"b-a","title":"Open child","issue_type":"task","status":"open","parent":"b-2","priority":1}
]
JSON
    ;;
  show)
    case "$2" in
      b-2)
        echo '[{"id":"b-2","title":"Second","issue_type":"task","status":"closed","parent":"b-epic","priority":1,"created_at":"2026-12-01T09:00:00Z","updated_at":"2026-12-01T09:00:00Z"}]'
        ;;
      b-epic)
        case "$PARENT_MODE" in
          closed)
            echo '[{"id":"b-epic","title":"Closed epic","issue_type":"epic","status":"closed","priority":1}]'
            ;;
          custom)
            echo '[{"id":"b-epic","title":"Custom epic","issue_type":"epic","status":"in_review","priority":1}]'
            ;;
          missing)
            echo '{"error":"no issues found matching the provided IDs"}'
            exit 1
            ;;
          error)
            echo 'database is locked' >&2
            exit 1
            ;;
          *)
            exit 2
            ;;
        esac
        ;;
      *) exit 1 ;;
    esac
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	board := BoardRepo(&Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}})

	wantChildren := []pipeline.Ref{
		{ID: "b-z", Title: "Closed child"},
		{ID: "b-a", Title: "Open child"},
	}

	for _, tc := range []struct {
		name       string
		seen       *pipeline.BoardBead
		openJSON   string
		parentMode string
		wantCalls  []string
		wantTitle  string
		wantErr    bool
	}{
		{
			name: "card path with matching title avoids parent lookup",
			seen: &pipeline.BoardBead{ID: "b-2", Parent: "b-epic", Epic: "Board epic"},
			wantCalls: []string{
				"show b-2 --json",
				"list --parent b-2 --status all --json --brief -n 0",
			},
			wantTitle: "Board epic",
		},
		{
			name:       "card path with mismatched parent falls back to show",
			seen:       &pipeline.BoardBead{ID: "b-2", Parent: "b-old", Epic: "Old epic"},
			parentMode: "closed",
			wantCalls: []string{
				"show b-2 --json",
				"list --parent b-2 --status all --json --brief -n 0",
				"show b-epic --json",
			},
			wantTitle: "Closed epic",
		},
		{
			name:     "direct path with open-list parent avoids show",
			openJSON: `[{"id":"b-epic","title":"Open epic","issue_type":"epic","status":"open","priority":1}]`,
			wantCalls: []string{
				"show b-2 --json",
				"list --json --brief -n 0 --status open,in_progress,blocked,deferred",
				"list --parent b-2 --status all --json --brief -n 0",
			},
			wantTitle: "Open epic",
		},
		{
			name:     "direct path with untitled open-list parent avoids show",
			openJSON: `[{"id":"b-epic","title":"","issue_type":"epic","status":"open","priority":1}]`,
			wantCalls: []string{
				"show b-2 --json",
				"list --json --brief -n 0 --status open,in_progress,blocked,deferred",
				"list --parent b-2 --status all --json --brief -n 0",
			},
			wantTitle: "",
		},
		{
			name:       "direct path with closed parent uses fallback lookup",
			parentMode: "closed",
			wantCalls: []string{
				"show b-2 --json",
				"list --json --brief -n 0 --status open,in_progress,blocked,deferred",
				"list --parent b-2 --status all --json --brief -n 0",
				"show b-epic --json",
			},
			wantTitle: "Closed epic",
		},
		{
			name:       "fallback parent with custom status clears title",
			seen:       &pipeline.BoardBead{ID: "b-2", Parent: "b-epic", Epic: ""},
			parentMode: "custom",
			wantCalls: []string{
				"show b-2 --json",
				"list --parent b-2 --status all --json --brief -n 0",
				"show b-epic --json",
			},
			wantTitle: "",
		},
		{
			name:       "missing parent keeps panel usable",
			parentMode: "missing",
			wantCalls: []string{
				"show b-2 --json",
				"list --json --brief -n 0 --status open,in_progress,blocked,deferred",
				"list --parent b-2 --status all --json --brief -n 0",
				"show b-epic --json",
			},
			wantTitle: "",
		},
		{
			name:       "other parent lookup error fails read",
			parentMode: "error",
			wantCalls: []string{
				"show b-2 --json",
				"list --json --brief -n 0 --status open,in_progress,blocked,deferred",
				"list --parent b-2 --status all --json --brief -n 0",
				"show b-epic --json",
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callsFile := filepath.Join(t.TempDir(), "calls")
			t.Setenv("CALLS", callsFile)
			t.Setenv("OPEN_JSON", tc.openJSON)
			t.Setenv("PARENT_MODE", tc.parentMode)

			d, err := board.Bead(t.Context(), "b-2", tc.seen)
			raw, readErr := os.ReadFile(callsFile)
			if readErr != nil {
				t.Fatal(readErr)
			}
			gotCalls := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if !slices.Equal(gotCalls, tc.wantCalls) {
				t.Errorf("bd calls = %q, want %q", gotCalls, tc.wantCalls)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected parent lookup error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("Bead: %v", err)
			}
			if d.Parent == nil || *d.Parent != (pipeline.Ref{ID: "b-epic", Title: tc.wantTitle}) {
				t.Errorf("parent = %+v, want {ID:b-epic Title:%q}", d.Parent, tc.wantTitle)
			}
			if !slices.Equal(d.Children, wantChildren) {
				t.Errorf("children = %+v, want %+v", d.Children, wantChildren)
			}
			if d.Column != pipeline.ColDone {
				t.Errorf("column = %q, want %q", d.Column, pipeline.ColDone)
			}
		})
	}
}

func TestE2EBoardDeps(t *testing.T) {
	h := newHarness(t, 1, false)
	board := BoardRepo(h.r)
	file := func(title string, prio int, deps ...string) string {
		t.Helper()
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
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

	bs, err := readBeads(h.ctx, board)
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
	d, err := board.Bead(h.ctx, second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.WaitsOn, []pipeline.Ref{{ID: first, Title: "First"}}) || len(d.Unlocks) != 0 {
		t.Errorf("detail second = waitsOn:%+v unlocks:%+v", d.WaitsOn, d.Unlocks)
	}
}

func TestBoardStaleLaterWithFakeBD(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	updates := filepath.Join(dir, "updates.log")
	staleAt := time.Now().UTC().Add(-15 * 24 * time.Hour).Format(time.RFC3339)
	freshAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	// Fake bd: list --brief omits description; full list (no --brief) and show
	// return full description so BoardRepo hashes the full content for Seen.
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
  list)
    case " $* " in
      *" --status closed "*)
        echo '[]'
        ;;
      *" --brief "*)
        cat <<'JSON'
[
  {"id":"b-stale","title":"Old follow-up","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"},
  {"id":"b-race","title":"Raced follow-up","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"},
  {"id":"b-fresh","title":"Recent later","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}
]
JSON
        ;;
      *)
        cat <<'JSON'
[
  {"id":"b-stale","title":"Old follow-up","description":"full body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"},
  {"id":"b-race","title":"Raced follow-up","description":"raced body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"},
  {"id":"b-fresh","title":"Recent parked","description":"fresh body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}
]
JSON
        ;;
    esac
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
        echo '[{"id":"b-fresh","title":"Recent later","description":"fresh body","issue_type":"task","status":"deferred","priority":3,"updated_at":"%s"}]'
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
`, staleAt, staleAt, freshAt, staleAt, staleAt, freshAt, filepath.Join(dir, "edited"), staleAt, staleAt, staleAt, freshAt, updates)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := &Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "app")}
	board := BoardRepo(repo)

	got, err := readBeads(t.Context(), board)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]pipeline.BoardBead{}
	for _, b := range got {
		byID[b.ID] = b
	}
	if b := byID["b-stale"]; !b.StaleLater || b.Seen == "" || b.Owner != pipeline.OwnerLater {
		t.Fatalf("b-stale = %+v, want StaleLater with Seen", b)
	}
	// Every bead in Later may be queued, so it too is read in full for Seen.
	if b := byID["b-fresh"]; b.StaleLater || !b.CanQueue || b.Seen == "" || b.Owner != pipeline.OwnerLater {
		t.Fatalf("b-fresh = %+v, want non-stale in Later, with Queue it and Seen", b)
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
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
			Title: title, Type: "task", Description: "follow-up", Status: beads.StatusDeferred, Priority: 3,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	keep := fileDeferred("Changed bead in Later")
	drop := fileDeferred("Untouched bead in Later")
	seenKeep := pipeline.Hash(h.show(keep))
	seenDrop := pipeline.Hash(h.show(drop))

	// Edit keep after the board loaded it.
	if err := h.bd.Update(h.ctx, keep, "eric", beads.Update{Text: &beads.Text{Title: "Changed bead in Later (edited)", Description: "follow-up", Priority: 3}}); err != nil {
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
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Risky", Type: "task", Description: "why", Acceptance: "- [ ] ok",
		Design: "x.go. Out of scope: y.", Priority: 2, Labels: []string{beads.Ready, "size:s", pipeline.Refined, beadtype.RiskLabel("security")}})
	if err != nil {
		t.Fatal(err)
	}
	find := func() pipeline.BoardBead {
		t.Helper()
		bs, err := readBeads(h.ctx, board)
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
	if _, err := board.Later(h.ctx, id, find().Seen); err != nil {
		t.Fatal(err)
	}
	b := find()
	if b.Column != pipeline.ColLater || !b.CanQueue || b.CanLater {
		t.Fatalf("after not now: %+v", b)
	}
	if _, err := board.Queue(h.ctx, id, b.Seen); err != nil {
		t.Fatal(err)
	}
	if b := find(); b.Column != pipeline.ColQueued {
		t.Errorf("after queue it: %+v", b)
	}
	if x := h.show(id); x.Has(beads.SetAside) || !x.Has(beadtype.RiskLabel("security")) || x.Status != beads.StatusOpen {
		t.Errorf("queued bead: %s %v; want open, its risk allowed, nothing set aside", x.Status, x.Labels)
	}
}

func TestBoardBeadsCallCountWithFakeBD(t *testing.T) {
	requireBoardShell(t)
	now := time.Now().UTC()
	recentAt := now.Add(-2 * time.Hour).Format(time.RFC3339)
	oldAt := now.Add(-10 * 24 * time.Hour).Format(time.RFC3339)
	staleAt := now.Add(-15 * 24 * time.Hour).Format(time.RFC3339)

	// The board read: every bead and the brief, each repo once, and what the
	// idle goals are read from.
	runRead := func(t *testing.T, readyCount, closedCount int) ([]string, map[string]pipeline.BoardBead, board.RepoBeads) {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "bd")
		callsLog := filepath.Join(dir, "calls.log")
		openJSON := filepath.Join(dir, "open.json")
		closedJSON := filepath.Join(dir, "closed.json")
		extraJSON := filepath.Join(dir, "extra.json")

		var openItems []string
		for i := 1; i <= readyCount; i++ {
			openItems = append(openItems, fmt.Sprintf(
				`{"id":"b-ready-%d","title":"Ready %d","issue_type":"task","status":"open","priority":2,"parent":"b-epic","labels":["ready","refined","size:s"],"description":"desc %d","design":"x.go. Out of scope: y.","acceptance_criteria":"- [ ] ok","created_at":"%s","updated_at":"%s"}`,
				i, i, i, recentAt, recentAt,
			))
		}
		openItems = append(openItems,
			fmt.Sprintf(`{"id":"b-queued","title":"Queued","issue_type":"task","status":"open","priority":2,"labels":["stage:implement","goal:faster-builds"],"created_at":"%s","updated_at":"%s"}`, recentAt, recentAt),
			fmt.Sprintf(`{"id":"b-ci","title":"In CI","issue_type":"task","status":"open","priority":2,"labels":["stage:ci"],"created_at":"%s","updated_at":"%s"}`, recentAt, recentAt),
			fmt.Sprintf(`{"id":"b-waits","title":"Waits","issue_type":"task","status":"blocked","priority":2,"labels":["stage:review","needs-human"],"metadata":{"factory":{"v":%d,"question":{"id":"1","proposal":"I'll retry.","ask":"Retry?","options":[{"choice":"Retry","consequence":"it runs"},{"choice":"Stop","consequence":"it waits"}],"pick":"A","why":"safe"}}},"created_at":"%s","updated_at":"%s"}`, pipeline.StateVersion, recentAt, recentAt),
		)
		openItems = append(openItems, fmt.Sprintf(
			`{"id":"b-stale","title":"Stale parked","issue_type":"task","status":"deferred","priority":3,"description":"stale body","created_at":"%s","updated_at":"%s"}`,
			staleAt, staleAt,
		))
		if err := os.WriteFile(openJSON, []byte("[\n"+strings.Join(openItems, ",\n")+"\n]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		closed := []string{
			fmt.Sprintf(`{"id":"b-epic","title":"Closed epic","issue_type":"epic","status":"closed","priority":2,"updated_at":"%s"}`, oldAt),
			fmt.Sprintf(`{"id":"b-ancient","title":"Old done","issue_type":"task","status":"closed","priority":2,"labels":["goal:old-goal","source:follow-up"],"updated_at":"%s"}`, oldAt),
		}
		extras := []string{
			`{"id":"b-origin","title":"Custom-status origin","status":"custom","metadata":{"factory":{"v":1,"pr":"https://github.com/acme/project/pull/42"}}}`,
		}
		for i := 1; i <= closedCount; i++ {
			closed = append(closed, fmt.Sprintf(
				`{"id":"b-done-%d","title":"Recent done","issue_type":"task","status":"closed","priority":2,"parent":"b-epic","dependencies":[{"id":"b-origin","dependency_type":"discovered-from"}],"updated_at":"%s"}`,
				i, recentAt,
			))
			description := ""
			if i == 1 {
				description = "Escaped from https://github.com/acme/project/pull/17, merged as abcdef0."
			}
			extras = append(extras, fmt.Sprintf(`{"id":"b-done-%d","description":%q}`, i, description))
		}
		if err := os.WriteFile(closedJSON, []byte("["+strings.Join(closed, ",")+"]"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(extraJSON, []byte("["+strings.Join(extras, ",")+"]"), 0o644); err != nil {
			t.Fatal(err)
		}

		script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$1" in
  list)
    case " $* " in
      *" --status closed "*)
        cat %q
        ;;
      *" --brief "*)
        echo "unexpected --brief for non-closed list: $*" >&2
        exit 1
        ;;
      *" --id "*)
        cat %q
        ;;
      *)
        cat %q
        ;;
    esac
    ;;
  kv)
    [ "$3" = factory.brief ] || { echo '{"found":false}'; exit 0; }
    echo '{"found":true,"value":"{\\"purpose\\":\\"p\\",\\"goals\\":[{\\"id\\":\\"faster-builds\\",\\"goal\\":\\"Fast.\\",\\"done\\":\\"d\\"},{\\"id\\":\\"old-goal\\",\\"goal\\":\\"Old.\\",\\"done\\":\\"d\\"}]}"}'
    ;;
  *)
    echo "unexpected bd call: $*" >&2
    exit 1
    ;;
esac
`, callsLog, closedJSON, extraJSON, openJSON)
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		repo := &Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "app")}
		srv, err := board.New([]board.Repo{BoardRepo(repo)}, fstest.MapFS{})
		if err != nil {
			t.Fatal(err)
		}
		l, url, err := srv.Listen()
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
		host, key, _ := strings.Cut(strings.TrimPrefix(url, "http://"), "/#key=")
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan error, 1)
		go func() { stopped <- srv.Run(ctx) }()
		defer func() {
			cancel()
			if err := <-stopped; err != nil {
				t.Errorf("Run: %v", err)
			}
		}()
		// The board shows the beads first, and the brief's goals once read.
		var v board.View
		for deadline := time.Now().Add(10 * time.Second); len(v.Repos) == 0 || len(v.Repos[0].Goals) == 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("board(%d ready): no goals on %+v", readyCount, v)
			}
			req := httptest.NewRequest("GET", "/api/board", nil)
			req.Host = host
			req.Header.Set(board.KeyHeader, key)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			v = board.View{}
			if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || len(v.Repos) != 1 || v.Repos[0].Error != "" {
				t.Fatalf("board(%d ready): %v %s", readyCount, err, w.Body.String())
			}
		}
		raw, err := os.ReadFile(callsLog)
		if err != nil {
			t.Fatal(err)
		}
		calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
		byID := make(map[string]pipeline.BoardBead, len(v.Repos[0].Beads))
		for _, b := range v.Repos[0].Beads {
			byID[b.ID] = b
		}
		return calls, byID, v.Repos[0]
	}

	wantCalls := []string{
		"list --json -n 0 --status open,in_progress,blocked,deferred",
		"list --json --brief -n 0 --status closed",
		"list --json -n 0 --all --id b-done-1,b-origin",
		"kv get factory.brief --json",
		"kv get factory.goal-notyet --json",
	}
	var callsOne, callsFive []string
	t.Run("1 ready bead", func(t *testing.T) {
		var byID map[string]pipeline.BoardBead
		var rb board.RepoBeads
		callsOne, byID, rb = runRead(t, 1, 1)
		if !slices.Equal(callsOne, wantCalls) {
			t.Errorf("1-ready calls = %q, want %q", callsOne, wantCalls)
		}
		if b := byID["b-ready-1"]; !b.MeetsBar || b.Seen == "" || b.Epic != "Closed epic" {
			t.Errorf("b-ready-1 = %+v, want MeetsBar with Seen and closed epic title", b)
		}
		if b := byID["b-stale"]; !b.StaleLater || b.Seen == "" {
			t.Errorf("b-stale = %+v, want StaleLater with Seen", b)
		}
		if b, ok := byID["b-done-1"]; !ok || b.Column != pipeline.ColDone || b.Epic != "Closed epic" || b.FromPR != "https://github.com/acme/project/pull/17" {
			t.Errorf("b-done = %+v (present=%v), want recent Done with closed epic title", b, ok)
		}
		if _, ok := byID["b-ancient"]; ok {
			t.Errorf("b-ancient should not be on the board")
		}
		if b := byID["b-queued"]; b.Place != 1 || b.Goal != "faster-builds" {
			t.Errorf("b-queued = %+v, want first in the queue, serving faster-builds", b)
		}
		if b := byID["b-ci"]; b.Stage != pipeline.BuildCI {
			t.Errorf("b-ci = %+v, want stage ci", b)
		}
		if b := byID["b-waits"]; b.Seen == "" || b.Question == nil || b.Question.ID != "1" || len(b.Question.Options) != 2 {
			t.Errorf("b-waits = %+v, want its seen stamp and question", b)
		}
		if want := []board.Goal{{ID: "faster-builds", Goal: "Fast."}, {ID: "old-goal", Goal: "Old."}}; !slices.Equal(rb.Goals, want) {
			t.Errorf("goals = %+v, want %+v", rb.Goals, want)
		}
		// faster-builds has open work; old-goal's last bead closed ten days ago.
		if want := []string{"old-goal"}; !slices.Equal(rb.Idle, want) {
			t.Errorf("idle goals = %q, want %q", rb.Idle, want)
		}
	})
	t.Run("5 ready beads", func(t *testing.T) {
		var byID map[string]pipeline.BoardBead
		callsFive, byID, _ = runRead(t, 5, 5)
		wantFive := slices.Clone(wantCalls)
		wantFive[2] = "list --json -n 0 --all --id b-done-1,b-done-2,b-done-3,b-done-4,b-done-5,b-origin"
		if !slices.Equal(callsFive, wantFive) {
			t.Errorf("5-ready calls = %q, want %q", callsFive, wantFive)
		}
		if card := byID["b-done-2"]; card.From == nil || card.From.Title != "Custom-status origin" ||
			card.FromPR != "https://github.com/acme/project/pull/42" {
			t.Errorf("origin = (%+v, %q), want custom-status origin and PR #42", card.From, card.FromPR)
		}
		for i := 1; i <= 5; i++ {
			id := fmt.Sprintf("b-ready-%d", i)
			if b := byID[id]; !b.MeetsBar || b.Seen == "" {
				t.Errorf("%s = %+v, want MeetsBar with Seen", id, b)
			}
		}
	})
	if len(callsOne) > 0 && len(callsFive) > 0 && len(callsFive) != len(callsOne) {
		t.Errorf("5-ready calls = %q, want same as 1-ready (%q)", callsFive, callsOne)
	}
}

func TestBoardRecoversProvenanceFromFailedBatch(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	script := `#!/bin/sh
case "$*" in
  "list --json -n 0 --all --id broken,good,origin")
    echo 'database is locked' >&2
    exit 1
    ;;
  "list --json -n 0 --all --id broken")
    echo '[]'
    ;;
  "list --json -n 0 --all --id good,origin")
    echo '[{"id":"good","description":"Escaped from https://github.com/acme/project/pull/17, merged as abcdef0."},{"id":"origin","title":"Origin"}]'
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	b := boardRepo{&Repo{BD: &beads.Client{Dir: dir, Bin: bin}}}
	now := time.Now()
	all := []beads.Bead{
		{
			ID: "broken", Status: beads.StatusClosed, UpdatedAt: now,
			Dependencies: []beads.Dep{{Type: "discovered-from", DependsOn: "origin"}},
		},
		{
			ID: "good", Status: beads.StatusClosed, UpdatedAt: now,
			Dependencies: []beads.Dep{{Type: "discovered-from", DependsOn: "origin"}},
		},
	}
	cards := b.boardBeads(t.Context(), all, now)
	if len(cards) != 2 || cards[1].FromPR != "https://github.com/acme/project/pull/17" ||
		cards[1].From == nil || cards[1].From.Title != "Origin" {
		t.Fatalf("cards = %+v, want the good card's recorded PR and origin", cards)
	}

	if broken := cards[0]; broken.From == nil || broken.From.Title != "Origin" || !broken.FromOriginRead || !broken.FromDescriptionUnread {
		t.Errorf("broken card = %+v, want resolved origin and incomplete PR provenance", broken)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := (boardRepo{}).readProvenance(ctx, []string{"good", "origin"}); len(got) != 0 {
		t.Fatalf("canceled read = %+v", got)
	}
}

func TestBoardProvenanceDoesNotRetryMissingIDs(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	calls := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> calls
echo '[]'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	b := boardRepo{&Repo{BD: &beads.Client{Dir: dir, Bin: bin}}}
	if found := b.readProvenance(t.Context(), []string{"missing-1", "missing-2", "missing-3"}); len(found) != 0 {
		t.Fatalf("found = %+v, want no beads", found)
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "list --json -n 0 --all --id missing-1,missing-2,missing-3\n"; string(got) != want {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func TestBoardAndDetailUseLaterOriginPR(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	recent := time.Now().UTC().Format(time.RFC3339)
	const pr = "https://github.com/acme/project/pull/349"
	const followUp = `[{"id":"follow-up","status":"open","description":"Follow-up from the review of PR #349.","dependencies":[{"id":"origin","dependency_type":"discovered-from"}]}]`
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "list --json -n 0 --status open,in_progress,blocked,deferred"|"show follow-up --json")
    echo '%s'
    ;;
  "list --json --brief -n 0 --status closed")
    echo '[{"id":"origin","title":"Original work","status":"closed","labels":["source:follow-up"],"updated_at":"%s"}]'
    ;;
  "list --json -n 0 --all --id origin")
    echo '[{"id":"origin","title":"Original work","status":"closed","metadata":{"factory":{"v":1,"pr":"%s"}}}]'
    ;;
  "list --parent follow-up --status all --json --brief -n 0")
    echo '[]'
    ;;
  *) echo "unexpected bd call: $*" >&2; exit 1 ;;
esac
`, followUp, recent, pr)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := BoardRepo(&Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}})
	cards, err := readBeads(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cards, func(card pipeline.BoardBead) bool { return card.ID == "follow-up" })
	if i < 0 {
		t.Fatal("follow-up missing from board")
	}
	card := &cards[i]
	if card.From == nil || card.From.Title != "Original work" || card.FromPR != pr {
		t.Fatalf("board origin = (%+v, %q), want Original work with matching PR", card.From, card.FromPR)
	}
	detail, err := r.Bead(t.Context(), card.ID, card)
	if err != nil {
		t.Fatal(err)
	}
	if detail.From == nil || *detail.From != *card.From || detail.FromPR != pr {
		t.Errorf("detail origin = (%+v, %q), want the board's origin and PR", detail.From, detail.FromPR)
	}
}

func TestE2EBoardFollowUpSource(t *testing.T) {
	h := newHarness(t, 0, false)
	h.setBD(h.bd.Client)
	board := BoardRepo(h.r)
	origin := h.bead("Original work", "original.txt", "done")
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{
		Source:      beadtype.FollowUp,
		Title:       "A finding",
		Type:        "bug",
		Deps:        []string{beadtype.DiscoveredFrom(origin)},
		Description: "Follow-up from the review of PR #42.",
	})
	if err != nil {
		t.Fatal(err)
	}
	setPR := func(url string) {
		t.Helper()
		state := pipeline.State{V: pipeline.StateVersion, PR: url}
		if err := h.bd.Update(h.ctx, origin, "eric", beads.Update{State: state}); err != nil {
			t.Fatal(err)
		}
	}
	checkSource := func(wantPR string) {
		t.Helper()
		cards, err := readBeads(h.ctx, board)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(cards, func(b pipeline.BoardBead) bool { return b.ID == id })
		if i < 0 {
			t.Fatal("follow-up missing from board")
		}
		detail, err := board.Bead(h.ctx, id, &cards[i])
		if err != nil {
			t.Fatal(err)
		}
		want := pipeline.Ref{ID: origin, Title: "Original work"}
		for _, b := range []pipeline.BoardBead{cards[i], detail.BoardBead} {
			if b.From == nil || *b.From != want {
				t.Errorf("origin = %+v, want %+v", b.From, want)
			}
			if b.FromPR != wantPR || b.FromPRNumber != "#42" {
				t.Errorf("origin PR = %q (%q), want %q (#42)", b.FromPR, b.FromPRNumber, wantPR)
			}
			if b.Source != "follow-up" || len(b.WaitsOn) != 0 {
				t.Errorf("source = %q, waits on %v, want a follow-up without blockers", b.Source, b.WaitsOn)
			}
		}
	}

	const pr = "https://github.com/acme/project/pull/42"
	setPR(pr)
	checkSource(pr)
	run(t, h.repo, "bd", "config", "set", "status.custom", "in_review")
	run(t, h.repo, "bd", "update", origin, "--status", "in_review")
	checkSource(pr)
	setPR("https://github.com/acme/project/pull/43")
	for _, b := range []string{origin, id} {
		if err := h.bd.Close(h.ctx, b, "eric", "done"); err != nil {
			t.Fatal(err)
		}
	}
	checkSource("#42")
}

func TestBoardParityWithShowFakeBD(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	now := time.Now().UTC()
	recentAt := now.Add(-time.Hour).Format(time.RFC3339)
	staleAt := now.Add(-15 * 24 * time.Hour).Format(time.RFC3339)

	beadsByID := map[string]string{
		"b-ready": fmt.Sprintf(
			`{"id":"b-ready","title":"Ready shaped","issue_type":"task","status":"open","priority":2,"labels":["ready","refined","size:s","sev:important"],"description":"why it matters","design":"board.go. Out of scope: caching.","acceptance_criteria":"- [ ] works","created_at":"%s","updated_at":"%s"}`,
			recentAt, recentAt,
		),
		"b-short": fmt.Sprintf(
			`{"id":"b-short","title":"Broken bug spec","issue_type":"bug","status":"open","priority":1,"labels":["ready","refined"],"description":"fails sometimes","design":"board.go","acceptance_criteria":"","created_at":"%s","updated_at":"%s"}`,
			recentAt, recentAt,
		),
		"b-plan": fmt.Sprintf(
			`{"id":"b-plan","title":"Ready with state","issue_type":"task","status":"open","priority":2,"labels":["ready","size:m"],"description":"body","design":"x.go. Out of scope: y.","acceptance_criteria":"- [ ] ok","metadata":{"factory":{"v":1,"planning":[{"ask":"Which?","proposal":"Use A.","why":"simpler","pick":"A","options":[{"choice":"A","consequence":"fast"},{"choice":"B","consequence":"slow"}]}]}},"created_at":"%s","updated_at":"%s"}`,
			recentAt, recentAt,
		),
		"b-stale": fmt.Sprintf(
			`{"id":"b-stale","title":"Stale follow-up","issue_type":"task","status":"deferred","priority":3,"labels":["area:board"],"description":"long description","design":"none","acceptance_criteria":"","created_at":"%s","updated_at":"%s"}`,
			staleAt, staleAt,
		),
	}
	for id, raw := range beadsByID {
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	openJSON := filepath.Join(dir, "open.json")
	if err := os.WriteFile(openJSON, []byte("[\n"+strings.Join([]string{
		beadsByID["b-ready"], beadsByID["b-short"], beadsByID["b-plan"], beadsByID["b-stale"],
	}, ",\n")+"\n]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
  list)
    case " $* " in
      *" --status closed "*) echo '[]' ;;
      *) cat %q ;;
    esac
    ;;
  show)
    f=%q/"$2.json"
    if [ ! -f "$f" ]; then exit 1; fi
    printf '['; cat "$f"; printf ']\n'
    ;;
  *)
    exit 1
    ;;
esac
`, openJSON, dir)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	repo := &Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "app")}
	got, err := readBeads(t.Context(), BoardRepo(repo))
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]pipeline.BoardBead, len(got))
	for _, b := range got {
		byID[b.ID] = b
	}

	checkNow := time.Now()
	for _, id := range []string{"b-ready", "b-short", "b-plan", "b-stale"} {
		t.Run(id, func(t *testing.T) {
			shown, err := repo.BD.Show(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			s, _, _ := pipeline.LoadState(shown)
			col := pipeline.Column(shown, s, false, checkNow)
			want := pipeline.Board(shown, col, false, checkNow)
			b, ok := byID[id]
			if !ok {
				t.Fatalf("%s missing from board", id)
			}
			if b.Seen != want.Seen || b.Ready != want.Ready || b.MeetsBar != want.MeetsBar ||
				b.NotWhy != want.NotWhy || b.StaleLater != want.StaleLater || b.Column != want.Column ||
				b.Questions != want.Questions || b.Owner != want.Owner || b.Signal != want.Signal {
				t.Errorf("board = %+v\nwant from show = %+v", b, want)
			}
		})
	}
	if byID["b-ready"].Seen == "" || !byID["b-ready"].Ready || !byID["b-ready"].MeetsBar {
		t.Errorf("b-ready = %+v, want ready and selectable with hash", byID["b-ready"])
	}
	if byID["b-short"].NotWhy == "" || !byID["b-short"].Ready || byID["b-short"].MeetsBar {
		t.Errorf("b-short = %+v, want ready with NotWhy reasons", byID["b-short"])
	}
	if byID["b-stale"].Seen == "" || !byID["b-stale"].StaleLater {
		t.Errorf("b-stale = %+v, want stale in Later with hash", byID["b-stale"])
	}
}

// TestE2EBoardListFullMatchesShow checks against real bd that ListFull carries
// every field pipeline.Hash, pipeline.QueueStage and pipeline.LoadState read.
func TestE2EBoardListFullMatchesShow(t *testing.T) {
	h := newHarness(t, 0, false)
	readyID, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
		Title: "Ready task", Type: "task", Description: "full description",
		Acceptance: "- [ ] works", Design: "board.go. Out of scope: caching.",
		Priority: 2, Labels: []string{beads.Ready, pipeline.Refined, "size:s"},
	})
	if err != nil {
		t.Fatal(err)
	}
	shortID, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
		Title: "Short bug", Type: "bug", Description: "no repro steps",
		Design: "board.go", Priority: 1, Labels: []string{beads.Ready, pipeline.Refined},
	})
	if err != nil {
		t.Fatal(err)
	}
	stateID, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
		Title: "Bead with state", Type: "task", Description: "has metadata",
		Acceptance: "- [ ] ok", Design: "x.go. Out of scope: y.",
		Priority: 2, Labels: []string{beads.Ready, "size:m"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, stateID, "eric", beads.Update{
		State: pipeline.State{V: pipeline.StateVersion, PR: "https://example.com/pr/1", PlanRounds: 1, ReplanFailed: "timed out"},
	}); err != nil {
		t.Fatal(err)
	}
	parkedID, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
		Title: "Parked bead", Type: "task", Description: "parked description",
		Design: "design text", Status: beads.StatusDeferred, Priority: 3,
	})
	if err != nil {
		t.Fatal(err)
	}

	listed, err := h.bd.ListFull(h.ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]beads.Bead, len(listed))
	for _, b := range listed {
		byID[b.ID] = b
	}
	for _, id := range []string{readyID, shortID, stateID, parkedID} {
		t.Run(id, func(t *testing.T) {
			fromList, ok := byID[id]
			if !ok {
				t.Fatalf("%s missing from ListFull", id)
			}
			fromShow := h.show(id)
			if pipeline.Hash(&fromList) != pipeline.Hash(fromShow) {
				t.Errorf("Hash(ListFull) = %s, Hash(Show) = %s", pipeline.Hash(&fromList), pipeline.Hash(fromShow))
			}
			stageList, errList := pipeline.QueueStage(&fromList)
			stageShow, errShow := pipeline.QueueStage(fromShow)
			if stageList != stageShow || fmt.Sprint(errList) != fmt.Sprint(errShow) {
				t.Errorf("QueueStage(ListFull) = (%q, %v), QueueStage(Show) = (%q, %v)", stageList, errList, stageShow, errShow)
			}
			sList, okList, eList := pipeline.LoadState(&fromList)
			sShow, okShow, eShow := pipeline.LoadState(fromShow)
			if okList != okShow || eList != nil || eShow != nil ||
				sList.V != sShow.V || sList.PR != sShow.PR || sList.PlanRounds != sShow.PlanRounds || sList.ReplanFailed != sShow.ReplanFailed {
				t.Errorf("LoadState(ListFull) = (%+v, %v, %v), LoadState(Show) = (%+v, %v, %v)", sList, okList, eList, sShow, okShow, eShow)
			}
		})
	}
}

func TestBoardBeadReadFailures(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	// Fake bd: the call named in $FAIL exits 1.
	script := `#!/bin/sh
call=$1
case " $* " in *" --parent "*) call=children ;; esac
[ "$call" = "$FAIL" ] && exit 1
case "$call" in
  list) echo '[{"id":"b-1","title":"First","issue_type":"task","status":"open","priority":2,"updated_at":"2026-12-08T08:00:00Z"}]' ;;
  children) echo '[{"id":"b-2","title":"Child","issue_type":"task","status":"closed","parent":"b-1","priority":2,"updated_at":"2026-12-08T08:00:00Z"}]' ;;
  show) echo '[{"id":"b-1","title":"First","issue_type":"task","status":"open","priority":2,"created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z"}]' ;;
  comments) if [ "$FAIL" = "block comments" ]; then exec sleep 60; fi; echo '[]' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := &Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "app")}
	r := BoardRepo(repo)

	t.Run("panel responds with comments blocked", func(t *testing.T) {
		t.Setenv("FAIL", "block comments")
		if err := repo.Log.Add(events.Event{Bead: "b-1", Event: events.CIFailed}); err != nil {
			t.Fatal(err)
		}
		srv, err := board.New([]board.Repo{r}, fstest.MapFS{})
		if err != nil {
			t.Fatal(err)
		}
		l, url, err := srv.Listen()
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
		host, key, _ := strings.Cut(strings.TrimPrefix(url, "http://"), "/#key=")
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/bead?repo=app&id=b-1", nil)
		req.Host = host
		req.Header.Set(board.KeyHeader, key)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		var d pipeline.BeadDetail
		if w.Code != http.StatusOK || ctx.Err() != nil {
			t.Fatalf("panel response = %d, %s (context: %v)", w.Code, w.Body, ctx.Err())
		}
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		if d.Title != "First" || d.Hash == "" || !d.CanQueue ||
			!slices.Equal(d.Children, []pipeline.Ref{{ID: "b-2", Title: "Child"}}) ||
			len(d.History) != 1 || d.History[0].What != "CI failed" {
			t.Errorf("detail = %+v", d)
		}
	})
	for _, call := range []string{"show", "list", "children"} {
		t.Run(call+" fails", func(t *testing.T) {
			t.Setenv("FAIL", call)
			if _, err := r.Bead(t.Context(), "b-1", nil); err == nil {
				t.Errorf("no error when bd %s fails", call)
			}
		})
	}
	t.Run("panel responds with journal unreadable", func(t *testing.T) {
		t.Setenv("FAIL", "")
		journalDir := t.TempDir()
		if err := os.MkdirAll(events.Path(journalDir), 0o755); err != nil {
			t.Fatal(err)
		}

		r := BoardRepo(&Repo{Path: journalDir, BD: repo.BD, Log: events.Open(journalDir, "app")})
		if _, err := r.Comments(t.Context(), "b-1"); err == nil {
			t.Error("comments succeeded with unreadable journal")
		}
		d, err := r.Bead(t.Context(), "b-1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if d.Column != pipeline.ColShaping || d.Title != "First" || !d.CanQueue {
			t.Errorf("detail = %+v", d)
		}
		if len(d.History) != 0 || !d.PlannerSince.IsZero() {
			t.Errorf("history = %v, planner since = %v", d.History, d.PlannerSince)
		}
	})
}

func TestE2EBoardBeadMatchesFullRead(t *testing.T) {
	h := newHarness(t, 1, false)
	board := BoardRepo(h.r)
	file := func(title, typ, parent string, deps ...string) string {
		t.Helper()
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
			Title: title, Type: typ, Description: "why", Acceptance: "- [ ] ok",
			Design: "x.go. Out of scope: y.", Priority: 2, Parent: parent, Deps: deps,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	closeBead := func(id string) {
		t.Helper()
		if err := h.bd.Close(h.ctx, id, "eric", "done"); err != nil {
			t.Fatal(err)
		}
	}
	epic := file("Epic", "epic", "")
	shipped := file("Shipped child", "task", epic)
	closeBead(shipped)
	open := file("Open child", "task", epic)
	waiter := file("Waiter", "task", "", open)
	doneEpic := file("Done epic", "epic", "")
	doneChild := file("Done child", "task", doneEpic)
	closeBead(doneChild)
	closeBead(doneEpic)
	for _, e := range []events.Event{
		{Bead: open, Event: events.CIFailed},
		{Bead: waiter, Event: events.BeadUnreadied, Detail: open},
		{Bead: doneChild, Event: events.BeadClosed},
	} {
		if err := h.r.Log.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.bd.Comment(h.ctx, open, "eric", "a note"); err != nil {
		t.Fatal(err)
	}

	// full is the panel as read from every bead and the whole log.
	full := func(id string) (pipeline.BeadDetail, []pipeline.Entry) {
		t.Helper()
		all, err := h.bd.List(h.ctx, "open,in_progress,blocked,deferred,closed", "")
		if err != nil {
			t.Fatal(err)
		}
		evs, err := events.Read(events.Path(h.repo))
		if err != nil {
			t.Fatal(err)
		}
		notes, err := h.bd.Comments(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var d pipeline.BeadDetail
		for _, o := range all {
			if o.ID == id && o.Parent != "" {
				d.Parent = &pipeline.Ref{ID: o.Parent}
			}
			if o.Parent == id {
				d.Children = append(d.Children, pipeline.Ref{ID: o.ID, Title: o.Title})
			}
		}
		for _, o := range all {
			if d.Parent != nil && o.ID == d.Parent.ID {
				d.Parent.Title = o.Title
			}
		}
		d.WaitsOn, d.Unlocks = pipeline.BeadLinks(id, all)
		var es, cs []pipeline.Entry
		for _, e := range evs {
			if e.Bead == id {
				es = append(es, pipeline.Entry{Time: e.Time, What: e.Event, Detail: e.Detail, Link: e.Link})
			}
		}
		for _, n := range notes {
			cs = append(cs, pipeline.Entry{Time: n.CreatedAt, Who: n.Author, What: "comment", Detail: n.Text})
		}
		d.History = pipeline.History(es, nil)
		return d, pipeline.History(es, cs)
	}
	refs := func(rs []pipeline.Ref) []pipeline.Ref {
		return slices.SortedFunc(slices.Values(rs), func(a, b pipeline.Ref) int { return strings.Compare(a.ID, b.ID) })
	}
	cases := []struct {
		name, id, parent string
		children         []string
		waitsOn, unlocks int
		history          int
	}{
		{"open bead", open, "Epic", nil, 0, 1, 2},
		{"bead that waits", waiter, "", nil, 1, 0, 1},
		{"closed bead under a closed epic", doneChild, "Done epic", nil, 0, 0, 1},
		{"epic with a closed child", epic, "", []string{shipped, open}, 0, 0, 0},
		{"closed epic", doneEpic, "", []string{doneChild}, 0, 0, 0},
	}
	// The panel reads the same with the board's read of the bead as without.
	onBoard, err := readBeads(h.ctx, board)
	if err != nil {
		t.Fatal(err)
	}
	seen := func(id string) *pipeline.BoardBead {
		for i := range onBoard {
			if onBoard[i].ID == id {
				return &onBoard[i]
			}
		}
		return nil
	}
	if seen(open) == nil || seen(waiter) == nil || seen(doneChild) == nil {
		t.Fatalf("board %+v lacks a bead", onBoard)
	}
	for _, c := range cases {
		for src, s := range map[string]*pipeline.BoardBead{"no board read": nil, "board read": seen(c.id)} {
			if src == "board read" && s == nil {
				continue
			}
			t.Run(c.name+"/"+src, func(t *testing.T) {
				got, err := board.Bead(h.ctx, c.id, s)
				if err != nil {
					t.Fatal(err)
				}
				want, wantMerged := full(c.id)
				if got.Parent == nil && c.parent != "" || got.Parent != nil && got.Parent.Title != c.parent {
					t.Errorf("parent = %+v; want title %q", got.Parent, c.parent)
				}
				if fmt.Sprint(got.Parent) != fmt.Sprint(want.Parent) {
					t.Errorf("parent = %+v; full read %+v", got.Parent, want.Parent)
				}
				var kids []string
				for _, r := range got.Children {
					kids = append(kids, r.ID)
				}
				slices.Sort(kids)
				slices.Sort(c.children)
				if !slices.Equal(kids, c.children) {
					t.Errorf("children = %v; want %v", kids, c.children)
				}
				if !slices.Equal(refs(got.Children), refs(want.Children)) {
					t.Errorf("children = %+v; full read %+v", got.Children, want.Children)
				}
				if len(got.WaitsOn) != c.waitsOn || len(got.Unlocks) != c.unlocks {
					t.Errorf("waits on %+v, unlocks %+v; want %d and %d", got.WaitsOn, got.Unlocks, c.waitsOn, c.unlocks)
				}
				if !slices.Equal(got.WaitsOn, want.WaitsOn) || !slices.Equal(got.Unlocks, want.Unlocks) {
					t.Errorf("waits on %+v, unlocks %+v; full read %+v, %+v", got.WaitsOn, got.Unlocks, want.WaitsOn, want.Unlocks)
				}
				if !slices.Equal(got.History, want.History) {
					t.Errorf("event history = %+v; full read %+v", got.History, want.History)
				}
				merged, err := board.Comments(h.ctx, c.id)
				if err != nil {
					t.Fatal(err)
				}
				if len(merged) != c.history || !slices.Equal(merged, wantMerged) {
					t.Errorf("merged history = %+v; full read %+v, want %d entries", merged, wantMerged, c.history)
				}
			})
		}
	}
}

// A repo's list.limit does not cut an epic's children short on its panel.
func TestE2EBoardBeadChildrenIgnoreListLimit(t *testing.T) {
	h := newHarness(t, 1, false)
	file := func(title, typ, parent string) string {
		t.Helper()
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
			Title: title, Type: typ, Description: "why", Acceptance: "- [ ] ok",
			Design: "x.go. Out of scope: y.", Priority: 2, Parent: parent,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	epic := file("Epic", "epic", "")
	shipped := file("Shipped child", "task", epic)
	if err := h.bd.Close(h.ctx, shipped, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	open := file("Open child", "task", epic)
	run(t, h.repo, "bd", "config", "set", "list.limit", "1")

	got, err := BoardRepo(h.r).Bead(h.ctx, epic, nil)
	if err != nil {
		t.Fatal(err)
	}
	var kids []string
	for _, r := range got.Children {
		kids = append(kids, r.ID)
	}
	slices.Sort(kids)
	want := []string{shipped, open}
	slices.Sort(want)
	if !slices.Equal(kids, want) {
		t.Errorf("children = %v; want %v", kids, want)
	}
}

// benchBeads is how many beads embeddedBoard generates.
const benchBeads = 300

// embeddedBoard is the board of a new repo whose bd runs in embedded Dolt
// mode, holding benchBeads beads in every status, under epics, some with
// comments, and the id of one bead with a parent, comments and events.
func embeddedBoard(b *testing.B) (board.Repo, string) {
	b.Helper()
	for _, tool := range []string{"git", "bd"} {
		if _, err := exec.LookPath(tool); err != nil {
			b.Skip(tool + " not on PATH")
		}
	}
	dir := b.TempDir()
	var rows bytes.Buffer
	statuses := []string{"open", "closed", "in_progress", "blocked", "deferred", "closed"}
	for i := 1; i <= benchBeads; i++ {
		id, epic := fmt.Sprintf("t-%d", i), (i-1)/50*50+1
		row := map[string]any{
			"id": id, "title": "Bead " + id, "issue_type": "task", "priority": 2,
			"status": statuses[i%len(statuses)], "description": "Why " + id,
			"acceptance_criteria": "- [ ] works", "design": "x.go. Out of scope: y.",
		}
		if i == epic {
			row["issue_type"] = "epic"
		} else {
			row["dependencies"] = []map[string]string{{"issue_id": id, "depends_on_id": fmt.Sprintf("t-%d", epic), "type": "parent-child"}}
		}
		if i%3 == 0 {
			row["labels"] = []string{beads.Ready, pipeline.Refined}
		}
		var notes []map[string]string
		for j := range i % 4 {
			notes = append(notes, map[string]string{"author": "eric", "text": fmt.Sprintf("Note %d on %s.", j, id)})
		}
		row["comments"] = notes
		if err := json.NewEncoder(&rows).Encode(row); err != nil {
			b.Fatal(err)
		}
	}
	jsonl := filepath.Join(dir, "beads.jsonl")
	if err := os.WriteFile(jsonl, rows.Bytes(), 0o644); err != nil {
		b.Fatal(err)
	}
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		b.Fatal(err)
	}
	for _, args := range [][]string{
		{"git", "init", "-q"},
		{"bd", "init", "--prefix", "t", "--quiet"},
		{"bd", "import", jsonl},
	} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			b.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	const id = "t-55"
	bd := &beads.Client{Dir: repo}
	x, err := bd.Show(b.Context(), id)
	if err != nil {
		b.Fatal(err)
	}
	// The panel reads a parent among the non-closed beads, so a closed one
	// would add a bd call to what the benchmark measures.
	parent, err := bd.Show(b.Context(), x.Parent)
	if err != nil {
		b.Fatal(err)
	}
	if parent.Status == beads.StatusClosed {
		b.Fatalf("%s's parent %s is closed", id, parent.ID)
	}
	if notes, err := bd.Comments(b.Context(), id); err != nil || len(notes) != 3 {
		b.Fatalf("%s has comments %v (%v); want 3", id, notes, err)
	}
	log := events.Open(repo, "t")
	for _, e := range []string{events.RunStarted, events.BranchPushed, events.PROpened, events.RunEnded} {
		if err := log.Add(events.Event{Bead: id, Event: e}); err != nil {
			b.Fatal(err)
		}
	}
	r := testRepo(&Repo{Name: "t", Path: repo, BD: bd, Log: log}, nil)
	return BoardRepo(r), id
}

// BenchmarkBoardRead reads the board of an embedded-mode repo.
func BenchmarkBoardRead(b *testing.B) {
	r, _ := embeddedBoard(b)
	for b.Loop() {
		read, goals := r.Read(b.Context())
		if g := goals(b.Context()); read.Err != nil || g.BriefErr != nil || g.IdleErr != nil {
			b.Fatal(read.Err, g.BriefErr, g.IdleErr)
		}
	}
}

// BenchmarkBoardBead reads one bead's panel in an embedded-mode repo, with
// the board's read of it, as the board opens a panel.
func BenchmarkBoardBead(b *testing.B) {
	r, id := embeddedBoard(b)
	bs, err := readBeads(b.Context(), r)
	if err != nil {
		b.Fatal(err)
	}
	i := slices.IndexFunc(bs, func(x pipeline.BoardBead) bool { return x.ID == id })
	if i < 0 {
		b.Fatalf("%s is not on the board", id)
	}
	for b.Loop() {
		if _, err := r.Bead(b.Context(), id, &bs[i]); err != nil {
			b.Fatal(err)
		}
	}
}

// The board's Not now on a Backlog bead that waits for the lead's answer
// parks it: deferred, set aside, with the hold taken off.
func TestE2EBoardLaterOnHeldBacklogBead(t *testing.T) {
	h := newHarness(t, 0, false)
	board := BoardRepo(h.r)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Held in the Backlog", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	find := func() pipeline.BoardBead {
		t.Helper()
		bs, err := readBeads(h.ctx, board)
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
	shown := find()
	if !shown.CanLater {
		t.Fatalf("held in the Backlog: %+v; want Not now offered", shown)
	}
	msg, err := board.Later(h.ctx, id, shown.Seen)
	if err != nil || !strings.Contains(msg, "is set for later") {
		t.Fatalf("Not now: %q, %v; want the move confirmed", msg, err)
	}
	if b := h.show(id); b.Status != beads.StatusDeferred || !b.Has(beads.SetAside) || b.Has(beads.NeedsHuman) {
		t.Errorf("parked: %s %v; want deferred and set aside, without the hold", b.Status, b.Labels)
	}
	if b := find(); b.Column != pipeline.ColLater {
		t.Errorf("after Not now: column %q, want %q", b.Column, pipeline.ColLater)
	}
}

// A closed bead in a state Lifecycle refuses stays on the board past
// DoneFor, in Needs you; a merged one leaves it.
func TestBoardBeadsKeepsIllegalClosed(t *testing.T) {
	dir := t.TempDir()
	b := boardRepo{&Repo{Name: "app", Path: dir, Log: events.Open(dir, "app")}}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * pipeline.DoneFor)
	all := []beads.Bead{
		{ID: "a-1", Status: beads.StatusClosed, UpdatedAt: old, Labels: []string{beads.SetAside}},
		{ID: "a-2", Status: beads.StatusClosed, UpdatedAt: old, Labels: []string{beads.StageMerge, pipeline.Refined}},
	}
	got := b.boardBeads(t.Context(), all, now)
	if len(got) != 1 || got[0].ID != "a-1" || got[0].Column != pipeline.ColNeedsYou || !strings.Contains(got[0].Signal, "set-aside") {
		t.Errorf("board = %+v, want only a-1 in Needs you with why", got)
	}
}

func TestBoardAndDetailDropFailedWithFakeBD(t *testing.T) {
	requireBoardShell(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	script := `#!/bin/sh
call=$1
case " $* " in *" --parent "*) call=children ;; esac
case "$call" in
  list)
    case " $* " in
      *" --status closed "*) echo '[]' ;;
      *)
        cat <<'JSON'
[
  {"id":"b-failed","title":"Failed drop","issue_type":"task","status":"open","priority":2,"labels":["stage:ci","drop-requested"],"created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z"},
  {"id":"b-pending","title":"Pending drop","issue_type":"task","status":"open","priority":2,"labels":["stage:ci","drop-requested"],"created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z"}
]
JSON
        ;;
    esac
    ;;
  show)
    case "$2" in
      b-failed) echo '[{"id":"b-failed","title":"Failed drop","issue_type":"task","status":"open","priority":2,"labels":["stage:ci","drop-requested"],"created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z"}]' ;;
      b-pending) echo '[{"id":"b-pending","title":"Pending drop","issue_type":"task","status":"open","priority":2,"labels":["stage:ci","drop-requested"],"created_at":"2026-12-08T08:00:00Z","updated_at":"2026-12-08T08:00:00Z"}]' ;;
      *) exit 1 ;;
    esac
    ;;
  children)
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
	log := events.Open(dir, "app")
	if err := log.Add(events.Event{Bead: "b-failed", Event: events.DropFailed, Detail: "gh failed"}); err != nil {
		t.Fatal(err)
	}
	board := BoardRepo(&Repo{Name: "app", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: log})

	cards, err := readBeads(t.Context(), board)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]pipeline.BoardBead, len(cards))
	for _, c := range cards {
		byID[c.ID] = c
	}

	for _, tc := range []struct {
		id         string
		col        string
		dropFailed bool
		signal     string
		tone       string
		needs      bool
	}{
		{"b-failed", pipeline.ColNeedsYou, true, "Drop failed", pipeline.ToneAlarm, true},
		{"b-pending", pipeline.ColBuilding, false, "Dropping", pipeline.ToneQuiet, false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			card, ok := byID[tc.id]
			if !ok {
				t.Fatalf("%s missing from board list", tc.id)
			}
			detail, err := board.Bead(t.Context(), tc.id, &card)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range []struct {
				where string
				v     pipeline.BoardBead
			}{
				{"board", card},
				{"detail", detail.BoardBead},
			} {
				if got.v.Column != tc.col || got.v.DropFailed != tc.dropFailed || got.v.Signal != tc.signal || got.v.Tone != tc.tone || got.v.Needs != tc.needs {
					t.Errorf("%s: got Column=%q DropFailed=%v Signal=%q Tone=%q Needs=%v; want Column=%q DropFailed=%v Signal=%q Tone=%q Needs=%v",
						got.where, got.v.Column, got.v.DropFailed, got.v.Signal, got.v.Tone, got.v.Needs,
						tc.col, tc.dropFailed, tc.signal, tc.tone, tc.needs)
				}
			}
		})
	}
}
