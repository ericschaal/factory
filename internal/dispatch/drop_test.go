package dispatch

import (
	"os"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/events"
)

// assertDropped checks everything one drop leaves behind: the PR closed, the
// worktree and both branches gone, the bead closed.
func (h *harness) assertDropped(id string) {
	h.t.Helper()
	if st := h.gh.find("1").state; st != "CLOSED" {
		h.t.Errorf("PR state %s, want CLOSED", st)
	}
	if b := h.show(id); b.Status != "closed" {
		h.t.Errorf("bead status %s, want closed", b.Status)
	}
	if wt := h.r.Git.WorktreePath(id); exists(wt) {
		h.t.Errorf("worktree %s still exists", wt)
	}
	if out := run(h.t, h.repo, "git", "branch", "--list", "bead/"+id); out != "" {
		h.t.Errorf("local branch still exists: %s", out)
	}
	if out := run(h.t, h.repo, "git", "ls-remote", "--heads", "origin", "bead/"+id); out != "" {
		h.t.Errorf("remote branch still exists: %s", out)
	}
}

// A PR closed on GitHub without merging is a drop: no question, and the
// worktree, branch and bead are cleaned up.
func TestE2EPRClosedOnGitHubDropsBead(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Closed", "c.txt", "c\n")
	h.until("ready to merge", 20, func() bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) })
	h.gh.mu.Lock()
	h.gh.find("1").state = "CLOSED"
	h.gh.mu.Unlock()
	h.until("dropped", 5, h.closed(id))
	h.assertDropped(id)
	if strings.Contains(h.n.texts(), "closed without merging") {
		t.Errorf("the lead was asked about a closed PR: %s", h.n.texts())
	}
}

// The lead's /drop closes the open PR with a comment and cleans up.
func TestE2ELeadDropClosesPR(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Dropped", "d.txt", "d\n")
	h.until("ready to merge", 20, func() bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) })
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "dropped") {
		t.Fatalf("drop said %q", msg)
	}
	h.assertDropped(id)
	if c := h.gh.find("1").comments; len(c) != 1 || !strings.Contains(c[0], id) {
		t.Errorf("PR comments %q", c)
	}
	// A second tap on Drop does nothing and says so.
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "already closed") {
		t.Fatalf("second drop said %q", msg)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// Every message from escalated carries a Drop button next to the option letters.
func TestEscalatedHasDropButton(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Asks", "a.txt", "a\n")
	h.d.escalated(h.ctx, h.r, h.show(id), nil, "")
	if len(h.n.sent) != 1 {
		t.Fatalf("sent %+v", h.n.sent)
	}
	opts := h.n.sent[0].Options
	if len(opts) == 0 || opts[len(opts)-1].Label != "Drop" || opts[len(opts)-1].Data != answerData("t", id, "drop") {
		t.Fatalf("options %+v", opts)
	}
}

// A bead a run holds is not dropped: the run would be left with its PR and worktree gone.
func TestLeadDropRefusedWhileRunHoldsBead(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Held", "h.txt", "h\n")
	if err := h.bd.Claim(h.ctx, id, "factory-20261201T000000Z-aaaaaa"); err != nil {
		t.Fatal(err)
	}
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "not dropped") {
		t.Fatalf("drop said %q", msg)
	}
	if b := h.show(id); b.Status != "in_progress" {
		t.Fatalf("bead %+v", b)
	}
}
