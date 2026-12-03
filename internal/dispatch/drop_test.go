package dispatch

import (
	"context"
	"html"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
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

// request is a drop request written on the bead directly, as /drop does.
func (h *harness) request(id string) {
	h.t.Helper()
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beads.DropRequested}}); err != nil {
		h.t.Fatal(err)
	}
}

// closedEvents counts the bead.closed events logged for the bead with detail.
func (h *harness) closedEvents(id, detail string) int {
	h.t.Helper()
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		h.t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Bead == id && e.Event == events.BeadClosed && e.Detail == detail {
			n++
		}
	}
	return n
}

// dropNotices counts the notices that a drop is done.
func (h *harness) dropNotices() int {
	return strings.Count(h.n.texts(), "🗑 Dropped")
}

// readyToMerge runs a bead to the head of the merge line, approved and green.
func (h *harness) readyToMerge(title string) string {
	h.t.Helper()
	id := h.bead(title, strings.ToLower(title)+".txt", title+"\n")
	h.until("ready to merge", 20, func() bool { return h.r.Log.Seen(id, events.ReadyToMerge, h.headOf(id)) })
	return id
}

// The lead's /drop only writes the request; the next tick closes the open PR
// with a comment and cleans up, and a later /drop says it is done.
func TestE2ELeadDropClosesPR(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Dropped")
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "drop under way") {
		t.Fatalf("drop said %q", msg)
	}
	if b := h.show(id); b.Status == "closed" || !b.Has(beads.DropRequested) {
		t.Fatalf("drop did more than write the request: %+v", b)
	}
	h.tick()
	h.assertDropped(id)
	if b := h.show(id); pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedDropped {
		t.Errorf("close reason %q", b.CloseReason)
	}
	if c := h.gh.find("1").comments; len(c) != 1 || !strings.Contains(c[0], id) {
		t.Errorf("PR comments %q", c)
	}
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "already dropped") {
		t.Fatalf("drop after the drop said %q", msg)
	}
}

// /drop on a merged bead writes nothing and says it is too late.
func TestE2ELeadDropAfterMerge(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Merged", "m.txt", "m\n")
	h.until("merged", 20, h.closed(id))
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "already merged: too late") {
		t.Fatalf("drop said %q", msg)
	}
	if b := h.show(id); b.Has(beads.DropRequested) {
		t.Errorf("drop wrote a request on a closed bead: %v", b.Labels)
	}
}

// Two requests for the same bead end in one drop, one event and one notice.
func TestE2EDropTwice(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Twice")
	for i := 0; i < 2; i++ {
		if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "drop under way") {
			t.Fatalf("drop %d said %q", i+1, msg)
		}
	}
	h.tick()
	h.tick()
	h.assertDropped(id)
	if n := h.closedEvents(id, "dropped"); n != 1 {
		t.Errorf("%d dropped events, want 1", n)
	}
	if n := h.dropNotices(); n != 1 {
		t.Errorf("%d drop notices, want 1:\n%s", n, h.n.texts())
	}
}

// A bead at the head of the merge line, approved and green, with a drop
// request, is never merged by the dispatcher, even while the drop fails.
func TestE2EDropBeatsMerge(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Race")
	main, _ := h.gh.git("rev-parse", "main")
	h.global.AutoMerge = true
	h.request(id)
	h.gh.mu.Lock()
	h.gh.closeErr = "GitHub is down"
	h.gh.mu.Unlock()
	h.tick()
	if st := h.gh.find("1").state; st != "OPEN" {
		t.Fatalf("PR state %s while the drop fails, want OPEN", st)
	}
	h.gh.mu.Lock()
	h.gh.closeErr = ""
	h.gh.mu.Unlock()
	h.tick()
	h.assertDropped(id)
	if now, _ := h.gh.git("rev-parse", "main"); now != main {
		t.Errorf("main moved from %s to %s", main, now)
	}
}

// A PR that merged before the drop, found when the drop reads it or when it
// closes it, closes the bead out as merged; the lead is told the merge came
// first.
func TestE2EDropFindsMerged(t *testing.T) {
	for _, c := range []struct {
		name  string
		merge func(h *harness)
	}{
		{"read", func(h *harness) { h.gh.mergeByHand(h.t, 1) }},
		{"close", func(h *harness) { h.gh.closeMerges = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.readyToMerge("Late")
			h.request(id)
			c.merge(h)
			h.tick()
			b := h.show(id)
			if b.Status != "closed" || pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedMerged {
				t.Fatalf("bead %s, closed %q; want closed as merged\n%s", b.Status, b.CloseReason, h.out.String())
			}
			if b.Has(beads.DropRequested) {
				t.Errorf("the drop request is still on the bead")
			}
			if h.closedEvents(id, "merged") != 1 || h.closedEvents(id, "dropped") != 0 {
				t.Errorf("events: merged %d, dropped %d", h.closedEvents(id, "merged"), h.closedEvents(id, "dropped"))
			}
			if !strings.Contains(h.n.texts(), "merged before the drop") || h.dropNotices() != 0 {
				t.Errorf("notices:\n%s", h.n.texts())
			}
		})
	}
}

// Killed mid-drop: the PR is closed, the bead still open with its request;
// the next tick finishes the drop.
func TestE2EDropFinishedAfterKill(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Killed")
	h.request(id)
	h.gh.mu.Lock()
	h.gh.find("1").state = "CLOSED"
	h.gh.mu.Unlock()
	h.tick()
	h.assertDropped(id)
	if h.closedEvents(id, "dropped") != 1 || h.dropNotices() != 1 {
		t.Errorf("events %d, notices %d; want one of each", h.closedEvents(id, "dropped"), h.dropNotices())
	}
}

// A request written while the dispatcher is down is carried out on its first
// tick, in any status but closed, with or without a stage, before any run.
func TestE2EDropRequestedBeforeStart(t *testing.T) {
	for _, c := range []struct {
		name   string
		status string
		labels []string // replacing stage:implement; nil keeps it
	}{
		{"queued", "open", nil},
		{"no stage, deferred", "deferred", []string{}},
		{"waiting on the lead", "blocked", []string{beads.StageReview, beads.NeedsHuman}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.bead("Early", "e.txt", "e\n")
			u := beads.Update{Status: c.status, Add: []string{beads.DropRequested}}
			if c.labels != nil {
				u.Remove, u.Add = []string{beads.StageImplement}, append(u.Add, c.labels...)
			}
			if err := h.bd.Update(h.ctx, id, "eric", u); err != nil {
				t.Fatal(err)
			}
			h.tick()
			if b := h.show(id); b.Status != "closed" || pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedDropped {
				t.Fatalf("bead %s, closed %q; want dropped\n%s", b.Status, b.CloseReason, h.out.String())
			}
			if len(h.be.specs) != 0 {
				t.Errorf("%d runs started", len(h.be.specs))
			}
			if h.closedEvents(id, "dropped") != 1 || h.dropNotices() != 1 {
				t.Errorf("events %d, notices %d; want one of each", h.closedEvents(id, "dropped"), h.dropNotices())
			}
		})
	}
}

// A bead a live run holds is left alone; it is dropped once the run ends.
func TestE2EDropWaitsForRun(t *testing.T) {
	h := newHarness(t, 1, false)
	release := make(chan struct{})
	h.be.script = func(agent.Spec) script {
		return func(ctx context.Context, s agent.Spec, killed <-chan struct{}) agent.Result {
			<-release
			return h.implement(ctx, s, killed)
		}
	}
	id := h.bead("Held", "h.txt", "h\n")
	h.d.Tick(h.ctx)
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "waits for") {
		t.Fatalf("drop said %q", msg)
	}
	h.d.Tick(h.ctx)
	if b := h.show(id); b.Status != "in_progress" {
		t.Fatalf("bead %s under a live run, want in_progress", b.Status)
	}
	close(release)
	h.until("dropped", 5, h.closed(id))
	h.assertDropped(id)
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
