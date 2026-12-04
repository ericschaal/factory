package dispatch

import (
	"os"
	"path/filepath"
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
	h.bd.Bin = wrapper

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
