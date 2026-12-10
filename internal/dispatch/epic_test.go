package dispatch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/pipeline"
)

// epic files an epic and returns its id.
func (h *harness) epic(title string) string {
	h.t.Helper()
	id, err := h.bd.Create(h.ctx, "eric", title, "epic", "2", "children take the stages", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// child makes bead id a child of epic.
func (h *harness) child(id, epic string) {
	h.t.Helper()
	run(h.t, h.repo, "bd", "update", id, "--parent", epic)
}

// An epic whose close fails right after its last child merges is closed on a
// later tick.
func TestE2EEpicClosedAfterFailedClose(t *testing.T) {
	h := newHarness(t, 1, true)
	epic := h.epic("Export")
	id := h.bead("Export CSV", "csv.txt", "csv\n")
	h.child(id, epic)

	// The wrapper fails the epic's close while the flag file is there.
	flag := filepath.Join(t.TempDir(), "fail")
	writeFile(t, flag, "")
	wrapper := filepath.Join(t.TempDir(), "bd")
	writeFile(t, wrapper, "#!/bin/sh\nif [ -e "+flag+" ]; then\n"+
		"  case \"$*\" in *\"close "+epic+" \"*) echo 'bd close: database locked' >&2; exit 1;; esac\nfi\nexec bd \"$@\"\n")
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	h.useBDWrapper(wrapper)

	h.until("child merged", 30, h.closed(id))
	h.tick()
	if b := h.show(epic); b.Status == "closed" {
		t.Fatalf("epic closed although bd close failed")
	}
	if want := "t " + epic + ": close epic: "; !strings.Contains(h.out.String(), want) {
		t.Errorf("the failed close is not logged (%q)\n--- dispatcher output\n%s", want, h.out.String())
	}

	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	h.tick()
	b := h.show(epic)
	if b.Status != "closed" {
		t.Fatalf("epic %s after the close works again, want closed\n--- dispatcher output\n%s", b.Status, h.out.String())
	}
	if b.CloseReason != pipeline.EpicReason {
		t.Errorf("close reason %q, want %q", b.CloseReason, pipeline.EpicReason)
	}
	if n := h.closedEvents(epic, "epic complete"); n != 1 {
		t.Errorf("%d epic complete events, want 1", n)
	}
}

// An epic whose last open child is dropped is closed; an epic with no
// children yet stays open.
func TestE2EEpicClosedWhenLastChildDropped(t *testing.T) {
	h := newHarness(t, 0, false) // cap 0: nothing starts
	epic := h.epic("Import")
	done := h.bead("Import CSV", "csv.txt", "csv\n")
	h.child(done, epic)
	if err := h.bd.Close(h.ctx, done, "eric", "done by hand"); err != nil {
		t.Fatal(err)
	}
	last := h.bead("Import JSON", "json.txt", "json\n")
	h.child(last, epic)
	empty := h.epic("Later")

	h.tick()
	if b := h.show(epic); b.Status == "closed" {
		t.Fatalf("epic closed with a child open")
	}
	h.request(last)
	h.tick()
	h.assertDroppedUnpushed(last)
	if b := h.show(epic); b.Status != "closed" {
		t.Errorf("epic %s after its last open child was dropped, want closed\n--- dispatcher output\n%s", b.Status, h.out.String())
	}
	if b := h.show(empty); b.Status != "open" {
		t.Errorf("childless epic %s, want open", b.Status)
	}
}

// An epic stays open while a child sits in a status the repo configured,
// such as in_review, and closes once that child closes.
func TestE2EEpicOpenWhileChildInCustomStatus(t *testing.T) {
	h := newHarness(t, 0, false) // cap 0: nothing starts
	run(t, h.repo, "bd", "config", "set", "status.custom", "in_review")
	epic := h.epic("Import")
	done := h.bead("Import CSV", "csv.txt", "csv\n")
	h.child(done, epic)
	if err := h.bd.Close(h.ctx, done, "eric", "done by hand"); err != nil {
		t.Fatal(err)
	}
	review := h.bead("Import JSON", "json.txt", "json\n")
	h.child(review, epic)
	run(t, h.repo, "bd", "update", review, "--status", "in_review")

	h.tick()
	// bd refuses to close an epic with an open child, so the dispatcher's
	// attempt shows only in its log.
	if strings.Contains(h.out.String(), epic+": close epic") {
		t.Fatalf("dispatcher tried to close the epic while child %s is in_review\n--- dispatcher output\n%s", review, h.out.String())
	}
	if b := h.show(epic); b.Status == "closed" {
		t.Fatalf("epic closed while child %s is in_review", review)
	}
	// The panel lists children in bd's built-in statuses only, as it did
	// when it read them from a list of those statuses.
	d, err := BoardRepo(h.r).Bead(h.ctx, epic, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []pipeline.Ref{{ID: done, Title: "Import CSV"}}; !slices.Equal(d.Children, want) {
		t.Errorf("panel children = %+v; want %+v", d.Children, want)
	}

	if err := h.bd.Close(h.ctx, review, "eric", "done by hand"); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if b := h.show(epic); b.Status != "closed" {
		t.Fatalf("epic %s after its last child closed, want closed\n--- dispatcher output\n%s", b.Status, h.out.String())
	}
}

// A bead's panel names its parent only when the parent is in one of bd's
// built-in statuses, as it did when it read titles from a list of them.
func TestE2EBoardBeadParentInCustomStatus(t *testing.T) {
	h := newHarness(t, 0, false) // cap 0: nothing starts
	run(t, h.repo, "bd", "config", "set", "status.custom", "in_review")
	epic := h.epic("Import")
	kid := h.bead("Import CSV", "csv.txt", "csv\n")
	h.child(kid, epic)
	run(t, h.repo, "bd", "update", epic, "--status", "in_review")

	d, err := BoardRepo(h.r).Bead(h.ctx, kid, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := (pipeline.Ref{ID: epic}); d.Parent == nil || *d.Parent != want {
		t.Errorf("panel parent = %+v; want %+v", d.Parent, want)
	}
}
