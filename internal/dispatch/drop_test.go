package dispatch

import (
	"html"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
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

// A bead that waits on the lead at review is closed out all the same when its
// PR is closed (a drop) or merged on GitHub meanwhile.
func TestE2EWaitingBeadClosedOutWhenPRCloses(t *testing.T) {
	for _, c := range []struct {
		name  string
		close func(h *harness)
		check func(h *harness, id string)
	}{
		{"closed", func(h *harness) {
			h.gh.mu.Lock()
			h.gh.find("1").state = "CLOSED"
			h.gh.mu.Unlock()
		}, func(h *harness, id string) { h.assertDropped(id) }},
		{"merged", func(h *harness) { h.gh.mergeByHand(h.t, 1) }, func(h *harness, id string) {
			if st := h.gh.find("1").state; st != "MERGED" {
				h.t.Errorf("PR state %s, want MERGED", st)
			}
			if wt := h.r.Git.WorktreePath(id); exists(wt) {
				h.t.Errorf("worktree %s still exists", wt)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.bead("Waiting", "w.txt", "w\n")
			h.until("ready to merge", 20, func() bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) })
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: "blocked", Remove: []string{beads.StageMerge}, Add: []string{beads.StageReview, beads.NeedsHuman}}); err != nil {
				t.Fatal(err)
			}
			c.close(h)
			h.tick()
			if b := h.show(id); b.Status != "closed" {
				t.Fatalf("bead status %s after the PR was %s, want closed", b.Status, c.name)
			}
			c.check(h, id)
		})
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

// An escalation leads with the proposal and offers OK, Stop and Tell me
// more; without a recorded question only Stop is left.
func TestEscalatedButtons(t *testing.T) {
	q := &contract.Question{Proposal: "I'll keep it small.", Ask: "Which?",
		Options: []contract.Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	cases := []struct {
		name   string
		q      *contract.Question
		line   string
		labels []string
	}{
		{"question", q, "I'll keep it small. OK?", []string{"OK", "Stop", "Tell me more"}},
		{"no question", nil, "no question was recorded", []string{"Stop"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.bead("Asks", "a.txt", "a\n")
			h.d.escalated(h.ctx, h.r, h.show(id), notify.Decision, c.q, "")
			if len(h.n.sent) != 1 || !strings.Contains(html.UnescapeString(h.n.sent[0].Text), c.line) {
				t.Fatalf("sent %+v", h.n.sent)
			}
			var labels []string
			for _, o := range h.n.sent[0].Options {
				labels = append(labels, o.Label)
				if o.Label == "Stop" && o.Data != answerData("t", id, "stop") {
					t.Errorf("Stop sends %q", o.Data)
				}
			}
			if !slices.Equal(labels, c.labels) {
				t.Fatalf("buttons %v, want %v", labels, c.labels)
			}
		})
	}
}
