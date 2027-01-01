package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// assertDropped checks everything one drop leaves behind: the PR closed, the
// worktree and both branches gone, the bead closed with no pipeline labels.
func (h *harness) assertDropped(id string) {
	h.t.Helper()
	if st := h.gh.find("1").state; st != "CLOSED" {
		h.t.Errorf("PR state %s, want CLOSED", st)
	}
	b := h.show(id)
	if b.Status != "closed" {
		h.t.Errorf("bead status %s, want closed", b.Status)
	}
	if left := pipeline.DropLabels(b); len(left) != 0 {
		h.t.Errorf("dropped bead kept pipeline labels %v (all: %v)", left, b.Labels)
	}
	if wt := h.wsDir(id); exists(wt) {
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
	before, _, err := pipeline.LoadState(h.show(id))
	if err != nil || !slices.Equal(before.ObservedPaths, []string{"c.txt"}) {
		t.Fatalf("published paths %v, error %v", before.ObservedPaths, err)
	}
	h.gh.mu.Lock()
	h.gh.find("1").state = "CLOSED"
	h.gh.mu.Unlock()
	h.until("dropped", 5, h.closed(id))
	h.assertDropped(id)
	after, ok, err := pipeline.LoadState(h.show(id))
	if err != nil || !ok || after.PR != before.PR || len(after.ObservedPaths) != 0 {
		t.Errorf("after drop got PR %q, paths %v, error %v", after.PR, after.ObservedPaths, err)
	}
	if strings.Contains(h.n.texts(), "closed without merging") {
		t.Errorf("the lead was asked about a closed PR: %s", h.n.texts())
	}
}

// The lead's drop request can land after the tick listed the bead it then
// drops for a PR closed on GitHub: the closed bead keeps no request.
func TestE2EDropStripsRequestLandedAfterList(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Raced")
	listed := h.show(id)
	h.request(id)
	h.gh.mu.Lock()
	h.gh.find("1").state = "CLOSED"
	h.gh.mu.Unlock()
	if _, _, err := h.d.dropBead(h.ctx, h.r, pipeline.View{Bead: listed}, nil, "PR closed"); err != nil {
		t.Fatal(err)
	}
	h.assertDropped(id)
}

func TestE2EClosedCleanupRetriesOnlyTheGuardedWrite(t *testing.T) {
	h := newHarness(t, 0, false)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{asking("x", "Export run history")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Export run history"]
	h.request(id)
	b, s, err := h.r.read(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	h.setBD(&changedAfterShow{beadStore: h.bd, change: func() {
		edit := s
		edit.Answer = "New history"
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: edit}); err != nil {
			t.Fatal(err)
		}
	}})
	dropped, _, err := h.d.dropBead(h.ctx, h.r, pipeline.View{Bead: b, State: s}, nil, pipeline.LeadDrop)
	if err != nil || !dropped {
		t.Fatalf("drop = %v, %v", dropped, err)
	}
	h.setBD(h.bd)
	before := h.show(id)
	if before.Status != beads.StatusClosed || !before.Has(beads.DropRequested) {
		t.Fatalf("expected a committed close and rejected cleanup: %s %v", before.Status, before.Labels)
	}
	h.tick()
	after, state, err := h.r.read(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	h.assertClosed(after)
	if state.Answer != "New history" || len(state.Planning) != 0 || after.Has(beads.DropRequested) {
		t.Fatalf("after retry: answer %q, questions %d, labels %v", state.Answer, len(state.Planning), after.Labels)
	}
	if !after.ClosedAt.Equal(before.ClosedAt) || h.closedEvents(id, "dropped") != 1 || h.dropNotices() != 0 {
		t.Error("cleanup replayed the drop")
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
			if wt := h.wsDir(id); exists(wt) {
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
			b := h.show(id)
			h.assertClosed(b)
			if c.name == "merged" && b.Stage() != beads.StageReview {
				t.Errorf("merge lost review history: %v", b.Labels)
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

// beadEvents returns all logged events for bead id with event name.
func (h *harness) beadEvents(id, name string) []events.Event {
	h.t.Helper()
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		h.t.Fatal(err)
	}
	var out []events.Event
	for _, e := range evs {
		if e.Bead == id && e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

// closedEvents counts the bead.closed events logged for the bead with detail.
func (h *harness) closedEvents(id, detail string) int {
	h.t.Helper()
	n := 0
	for _, e := range h.beadEvents(id, events.BeadClosed) {
		if e.Detail == detail {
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
	if n := len(h.beadEvents(id, events.DropRequested)); n != 1 {
		t.Errorf("%d drop.requested events, want 1", n)
	}
	if n := h.closedEvents(id, "dropped"); n != 1 {
		t.Errorf("%d dropped events, want 1", n)
	}
	if n := h.dropNotices(); n != 1 {
		t.Errorf("%d drop notices, want 1:\n%s", n, h.n.texts())
	}
}

// A bead at the head of the merge line, approved and green, with a drop
// request, is never merged by the dispatcher, even while the drop fails. The
// lead hears of the failure once, with the error, however many ticks it lasts.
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
	h.tick()
	if st := h.gh.find("1").state; st != "OPEN" {
		t.Fatalf("PR state %s while the drop fails, want OPEN", st)
	}
	var failed []string
	for _, m := range strings.Split(h.n.texts(), "\n---\n") {
		if strings.Contains(m, "🛑 Stuck") && strings.Contains(m, id) {
			failed = append(failed, m)
		}
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "GitHub is down") {
		t.Fatalf("failure notices for %s: %q, want one naming the error", id, failed)
	}
	h.gh.mu.Lock()
	h.gh.closeErr = ""
	h.gh.mu.Unlock()
	h.tick()
	h.assertDropped(id)
	if n := h.dropNotices(); n != 1 {
		t.Errorf("%d drop notices, want 1:\n%s", n, h.n.texts())
	}
	if now, _ := h.gh.git("rev-parse", "main"); now != main {
		t.Errorf("main moved from %s to %s", main, now)
	}
}

// A bead whose drop fails stays with the drop step: no other step of the
// tick acts on it, though it is still open and listed. Here bd refuses every
// close and every update that takes a stage off, so neither drop goes
// through, yet no run starts on the queued bead and the epic, all of whose
// children are closed, is not closed as done. Once bd works, both are dropped.
func TestE2EFailedDropHidesBeadFromOtherSteps(t *testing.T) {
	h := newHarness(t, 1, false)
	queued := h.bead("Queued", "q.txt", "q\n")
	epic := h.epic("Finished")
	kid := h.bead("Kid", "k.txt", "k\n")
	h.child(kid, epic)
	if err := h.bd.Close(h.ctx, kid, "eric", "done by hand"); err != nil {
		t.Fatal(err)
	}
	h.request(queued)
	h.request(epic)

	calls := filepath.Join(t.TempDir(), "calls")
	bin := filepath.Join(t.TempDir(), "bd")
	body := "#!/bin/sh\necho \"$*\" >> " + calls + "\nup=\nfor a; do\n" +
		"  [ \"$a\" = close ] && { echo 'database is locked' >&2; exit 1; }\n" +
		"  [ \"$a\" = update ] && up=1\n" +
		"  [ -n \"$up\" ] && [ \"$a\" = " + beads.StageImplement + " ] && { echo 'database is locked' >&2; exit 1; }\n" +
		"done\nexec bd \"$@\"\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	working := h.r.BD
	h.setBD(&beads.Client{Dir: h.repo, Bin: bin})
	h.tick()
	h.tick()
	for _, id := range []string{queued, epic} {
		if b := h.show(id); b.Status == "closed" || !b.Has(beads.DropRequested) {
			t.Fatalf("%s while bd fails: status %s, labels %v; want open with its request\n%s", id, b.Status, b.Labels, h.out.String())
		}
	}
	if n := len(h.be.specs); n != 0 {
		t.Errorf("%d runs started on a bead being dropped", n)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), pipeline.EpicReason) {
		t.Errorf("the epic being dropped was closed as done:\n%s", log)
	}

	h.setBD(working)
	h.tick()
	h.assertDroppedUnpushed(queued)
	if b := h.show(epic); b.Status != "closed" || pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedDropped {
		t.Errorf("epic %s, closed %q; want dropped\n%s", b.Status, b.CloseReason, h.out.String())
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

// A PR that merged before the drop of a bead whose state cannot be read does
// not close the bead out on a state it never read: the bead stays open with
// its request, and the lead hears once that its state cannot be read. The reset
// that notice gives lets the close-out finish.
func TestE2EDropFindsMergedStateUnreadable(t *testing.T) {
	for _, c := range []struct {
		name  string
		merge func(h *harness)
	}{
		{"read", func(h *harness) { h.gh.mergeByHand(h.t, 1) }},
		{"close", func(h *harness) { h.gh.closeMerges = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.readyToMerge("Unread")
			newer := map[string]int{"v": pipeline.StateVersion + 1}
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: newer, Add: []string{beads.DropRequested}}); err != nil {
				t.Fatal(err)
			}
			c.merge(h)
			h.tick()
			h.tick()
			b := h.show(id)
			if b.Status == "closed" || !b.Has(beads.DropRequested) {
				t.Fatalf("bead %s, closed %q, labels %v; want open with its drop request\n%s", b.Status, b.CloseReason, b.Labels, h.out.String())
			}
			if h.closedEvents(id, "merged") != 0 || h.closedEvents(id, "dropped") != 0 {
				t.Errorf("events: merged %d, dropped %d", h.closedEvents(id, "merged"), h.closedEvents(id, "dropped"))
			}
			texts := h.n.texts()
			if n := strings.Count(texts, "saved progress cannot be read"); n != 1 {
				t.Errorf("%d unreadable notices, want 1:\n%s", n, texts)
			}
			if strings.Contains(texts, "merged before the drop") || h.dropNotices() != 0 {
				t.Errorf("notices:\n%s", texts)
			}
			reset := []string{"bd", "update", id, "--unset-metadata", beads.MetaKey}
			if !strings.Contains(texts, strings.Join(reset, " ")) || strings.Contains(texts, "factory drop") {
				t.Errorf("want the reset and no second drop in the notice:\n%s", texts)
			}

			run(t, h.repo, reset[0], reset[1:]...)
			h.tick()
			if b := h.show(id); b.Status != "closed" || pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedMerged {
				t.Errorf("after the reset: bead %s, closed %q; want closed as merged\n%s", b.Status, b.CloseReason, h.out.String())
			}
		})
	}
}

// An earlier notice that a bead's state cannot be read does not silence the
// one that the same state holds its drop after its PR merged. The lead hears
// that once, across ticks and a restart.
func TestE2EDropHeldNoticeAfterUnreadableNotice(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.ci = func(string, int) string { return "pending" }
	id := h.bead("Unread", "unread.txt", "unread\n")
	h.until("at ci", 10, func() bool { b := h.show(id); return b.Stage() == beads.StageCI && b.Status == beads.StatusOpen })
	newer := map[string]int{"v": pipeline.StateVersion + 1}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: newer}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	before := h.n.messages()
	if n := strings.Count(h.n.texts(), "saved progress cannot be read"); n != 1 {
		t.Fatalf("%d unreadable notices before the drop, want 1:\n%s", n, h.n.texts())
	}

	h.gh.mergeByHand(t, 1)
	h.request(id)
	assertHeld := func(when string) {
		t.Helper()
		if b := h.show(id); b.Status != beads.StatusOpen || !b.Has(beads.DropRequested) {
			t.Fatalf("%s: bead %s, labels %v; want open with its drop request\n%s", when, b.Status, b.Labels, h.out.String())
		}
		added := h.n.messages()[len(before):]
		if len(added) != 1 {
			t.Fatalf("%s: %d notices since the drop, want 1: %+v", when, len(added), added)
		}
		for _, want := range []string{"its PR merged first", "bd update " + id + " --unset-metadata " + beads.MetaKey} {
			if !strings.Contains(added[0].Text, want) {
				t.Errorf("%s: notice lacks %q:\n%s", when, want, added[0].Text)
			}
		}
	}
	h.tick()
	assertHeld("first tick")
	h.tick()
	assertHeld("second tick")

	h.d.Shutdown()
	h.r.Log = events.Open(h.repo, h.r.Name)
	restarted := New(h.global, []*Repo{h.r}, h.d.Backends, h.n, &h.out)
	restarted.Workspace, restarted.Control = h.d.Workspace, h.d.Control
	t.Cleanup(restarted.Shutdown)
	h.d = restarted
	h.tick()
	assertHeld("after a restart")
}

// A drop whose state cannot be read and whose PR is open still drops: the PR
// is found by its branch.
func TestE2EDropStateUnreadable(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Unread")
	newer := map[string]int{"v": pipeline.StateVersion + 1}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: newer, Add: []string{beads.DropRequested}}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.assertDropped(id)
	if h.dropNotices() != 1 {
		t.Errorf("notices:\n%s", h.n.texts())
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
			b := h.show(id)
			if b.Status != "closed" || pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedDropped {
				t.Fatalf("bead %s, closed %q; want dropped\n%s", b.Status, b.CloseReason, h.out.String())
			}
			if left := pipeline.DropLabels(b); len(left) != 0 {
				t.Errorf("dropped bead kept pipeline labels %v (all: %v)", left, b.Labels)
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

// assertDroppedUnpushed checks a drop of a bead whose work never reached
// GitHub: no PR, no branch anywhere, no worktree, the bead closed as dropped
// with no pipeline labels.
func (h *harness) assertDroppedUnpushed(id string) {
	h.t.Helper()
	b := h.show(id)
	if b.Status != "closed" || pipeline.ClosedAs(b.CloseReason) != pipeline.ClosedDropped {
		h.t.Fatalf("bead %s, closed %q; want dropped\n%s", b.Status, b.CloseReason, h.out.String())
	}
	if left := pipeline.DropLabels(b); len(left) != 0 {
		h.t.Errorf("dropped bead kept pipeline labels %v (all: %v)", left, b.Labels)
	}
	h.gh.mu.Lock()
	prs := len(h.gh.prs)
	h.gh.mu.Unlock()
	if prs != 0 {
		h.t.Errorf("%d PRs opened", prs)
	}
	if wt := h.wsDir(id); exists(wt) {
		h.t.Errorf("worktree %s still exists", wt)
	}
	if out := run(h.t, h.repo, "git", "branch", "--list", "bead/"+id); out != "" {
		h.t.Errorf("local branch still exists: %s", out)
	}
	if out := run(h.t, h.repo, "git", "ls-remote", "--heads", "origin", "bead/"+id); out != "" {
		h.t.Errorf("remote branch still exists: %s", out)
	}
}

// A drop request on a bead a live run holds stops the run, once, however
// many ticks see it. The run's end applies nothing, counts no failure and
// tells the lead nothing: it only frees the claim and removes the worktree.
// The tick after drops the bead.
func TestE2EDropStopsLiveRun(t *testing.T) {
	h := newHarness(t, 1, false)
	release := make(chan struct{})
	h.be.script = func(agent.Spec) script {
		return func(ctx context.Context, s agent.Spec, killed <-chan struct{}) agentrun.Result {
			<-killed
			<-release
			// A run that finishes its work as it is stopped still returns it.
			return h.implement(ctx, s, killed)
		}
	}
	id := h.bead("Held", "h.txt", "h\n")
	h.d.Tick(h.ctx)
	h.be.mu.Lock()
	runs := slices.Clone(h.be.runs)
	h.be.mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("%d runs started, want 1", len(runs))
	}
	fr := runs[0]
	if msg := h.d.drop(h.ctx, h.r, id); !strings.Contains(msg, "stopping its run") {
		t.Fatalf("drop said %q", msg)
	}
	sent := len(h.n.messages())
	h.d.Tick(h.ctx)
	h.d.Tick(h.ctx)
	for deadline := time.Now().Add(5 * time.Second); fr.kills.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := fr.kills.Load(); n != 1 {
		t.Fatalf("Kill called %d times over two ticks, want 1", n)
	}
	if b := h.show(id); b.Status != "in_progress" {
		t.Fatalf("bead %s while its run lives, want in_progress", b.Status)
	}

	close(release)
	lr := h.d.liveRuns()[0]
	for deadline := time.Now().Add(5 * time.Second); len(lr.done) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	h.d.reapRuns(h.ctx)
	b := h.show(id)
	if b.Status != "open" || b.Assignee != "" || b.Stage() != beads.StageImplement {
		t.Fatalf("after the stopped run: status %s, assignee %q, stage %s; want the claim freed and nothing applied", b.Status, b.Assignee, b.Stage())
	}
	if recs := h.records(id); len(recs) != 0 {
		t.Errorf("records written for the stopped run: %+v", recs)
	}
	if wt := h.wsDir(id); exists(wt) {
		t.Errorf("worktree %s kept after the stopped run", wt)
	}
	if n := len(h.n.messages()); n != sent {
		t.Errorf("the lead heard of the stopped run:\n%s", h.n.texts())
	}

	h.tick()
	h.assertDroppedUnpushed(id)
	if n := fr.kills.Load(); n != 1 {
		t.Errorf("Kill called %d times in all, want 1", n)
	}
	if len(h.be.specs) != 1 {
		t.Errorf("%d runs started, want 1", len(h.be.specs))
	}
	if h.closedEvents(id, "dropped") != 1 || h.dropNotices() != 1 {
		t.Errorf("events %d, notices %d; want one of each", h.closedEvents(id, "dropped"), h.dropNotices())
	}
}

// A drop request on a bead with a live run whose claim was cleared or taken
// over still stops the run once and leaves the worktree intact until the run
// ends; once the run ends and no other claim holds the bead, a later tick
// drops it.
func TestE2EDropStopsLiveRunAfterClaimLost(t *testing.T) {
	cases := []struct {
		name     string
		status   string
		assignee string
		waits    bool // after the run ends, DropWaitRun holds until the claim is released
	}{
		{"claim cleared", "open", "", false},
		{"another assignee", "in_progress", "eric", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			release := make(chan struct{})
			closeRelease := sync.OnceFunc(func() { close(release) })
			t.Cleanup(closeRelease)
			h.be.script = func(agent.Spec) script {
				return func(ctx context.Context, s agent.Spec, killed <-chan struct{}) agentrun.Result {
					<-killed
					<-release
					return h.implement(ctx, s, killed)
				}
			}
			id := h.bead("Unclaimed", "u.txt", "u\n")
			h.d.Tick(h.ctx)
			h.be.mu.Lock()
			runs := slices.Clone(h.be.runs)
			h.be.mu.Unlock()
			if len(runs) != 1 {
				t.Fatalf("%d runs started, want 1", len(runs))
			}
			fr := runs[0]
			lr := h.d.liveRuns()[0]
			wt := h.wsDir(id)
			if !exists(wt) {
				t.Fatalf("worktree %s missing before drop", wt)
			}
			if err := h.bd.Update(h.ctx, id, lr.id, beads.Update{Status: "open", Assignee: beads.Ptr("")}); err != nil {
				t.Fatal(err)
			}
			if c.status != "open" || c.assignee != "" {
				if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: c.status, Assignee: beads.Ptr(c.assignee)}); err != nil {
					t.Fatal(err)
				}
			}
			h.request(id)

			h.d.Tick(h.ctx)
			h.d.Tick(h.ctx)
			for deadline := time.Now().Add(5 * time.Second); fr.kills.Load() == 0 && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			if n := fr.kills.Load(); n != 1 {
				t.Fatalf("Kill called %d times over two ticks, want 1", n)
			}
			if b := h.show(id); b.Status != c.status || b.Assignee != c.assignee || !b.Has(beads.DropRequested) {
				t.Fatalf("bead after drop tick: status %s, assignee %q, labels %v; want %s / %q with drop-requested",
					b.Status, b.Assignee, b.Labels, c.status, c.assignee)
			}
			if !exists(wt) {
				t.Fatalf("worktree %s removed while its run is still alive", wt)
			}

			closeRelease()
			for deadline := time.Now().Add(5 * time.Second); len(lr.done) == 0 && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			h.d.reapRuns(h.ctx)
			if recs := h.records(id); len(recs) != 0 {
				t.Errorf("records written for the stopped run: %+v", recs)
			}
			if evs := h.beadEvents(id, events.RunEnded); len(evs) != 1 || evs[0].Run != lr.id || evs[0].Detail != "stopped: the lead asked to drop it" {
				t.Errorf("run.ended events = %+v; want 1 for %s with drop detail", evs, lr.id)
			}
			if c.waits {
				h.tick()
				if b := h.show(id); b.Status != c.status || b.Assignee != c.assignee {
					t.Fatalf("bead dropped while held by %q: status %s, assignee %q", c.assignee, b.Status, b.Assignee)
				}
				if !exists(wt) {
					t.Fatalf("worktree %s removed while held by %q", wt, c.assignee)
				}
				if err := h.bd.Update(h.ctx, id, c.assignee, beads.Update{Status: "open", Assignee: beads.Ptr("")}); err != nil {
					t.Fatal(err)
				}
			}

			h.tick()
			h.assertDroppedUnpushed(id)
			if n := fr.kills.Load(); n != 1 {
				t.Errorf("Kill called %d times in all, want 1", n)
			}
			if len(h.be.specs) != 1 {
				t.Errorf("%d runs started, want 1", len(h.be.specs))
			}
			if h.closedEvents(id, "dropped") != 1 || h.dropNotices() != 1 {
				t.Errorf("events %d, notices %d; want one of each", h.closedEvents(id, "dropped"), h.dropNotices())
			}
		})
	}
}

// A run whose end finds the claim gone to another holder leaves the claim and
// workspace untouched, and still logs its RunEnded event with its usage.
func TestFinishDroppedLeavesAnotherClaim(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Taken", "t.txt", "t\n")
	h.workspace(id)
	wt := h.wsDir(id)
	const other = "factory-20261201T000000Z-other0"
	if err := h.bd.Claim(h.ctx, id, other); err != nil {
		t.Fatal(err)
	}
	h.request(id)
	const model = "claude:claude-sonnet-5-5"
	usage := agentrun.Usage{CostUSD: 0.42, Input: 100, Output: 50}
	lr := &liveRun{
		id:    "factory-20261201T000000Z-mine00",
		repo:  h.r,
		bead:  h.show(id),
		start: pipeline.Start{Model: model},
	}
	h.d.finish(h.ctx, lr, pipeline.Exit{Result: agentrun.Result{Usage: usage}})
	if b := h.show(id); b.Status != "in_progress" || b.Assignee != other {
		t.Fatalf("status %s, assignee %q; want the other claim untouched", b.Status, b.Assignee)
	}
	if !exists(wt) {
		t.Errorf("workspace %s removed when another holder holds the claim", wt)
	}
	got := h.beadEvents(id, events.RunEnded)
	if len(got) != 1 {
		t.Fatalf("%d run.ended events (%+v), want 1", len(got), got)
	}
	ev := got[0]
	if ev.Run != lr.id || ev.Model != model || ev.Detail != "stopped: the lead asked to drop it" ||
		ev.Link != logPath(h.r, lr.id) || ev.Usage == nil || *ev.Usage != usage {
		t.Errorf("run.ended = %+v (usage %+v); want run %s, model %s, detail %q, link %s, usage %+v",
			ev, ev.Usage, lr.id, model, "stopped: the lead asked to drop it", logPath(h.r, lr.id), usage)
	}
}

// When unclaim fails with an error other than beads.ErrGuard, finishDropped
// logs no RunEnded event and leaves the claim and workspace for recover.
func TestFinishDroppedUnclaimErrorDefersToRecover(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("UnclaimErr", "u.txt", "u\n")
	h.workspace(id)
	wt := h.wsDir(id)
	const runID = "factory-20261201T000000Z-mine00"
	if err := h.bd.Claim(h.ctx, id, runID); err != nil {
		t.Fatal(err)
	}
	h.request(id)
	lr := &liveRun{
		id:    runID,
		repo:  h.r,
		bead:  h.show(id),
		start: pipeline.Start{Model: "claude:claude-sonnet-5-5"},
		usage: agentrun.Usage{CostUSD: 0.15, Input: 40, Output: 10},
	}
	canceled, cancel := context.WithCancel(h.ctx)
	cancel()
	h.d.finishDropped(canceled, lr)
	if b := h.show(id); b.Status != "in_progress" || b.Assignee != runID {
		t.Fatalf("status %s, assignee %q; want claim left for recover", b.Status, b.Assignee)
	}
	if !exists(wt) {
		t.Errorf("workspace %s removed after unclaim error", wt)
	}
	if evs := h.beadEvents(id, events.RunEnded); len(evs) != 0 {
		t.Errorf("run.ended events after unclaim error = %+v, want none", evs)
	}
	// The next tick's recover retries finishDropped, logs RunEnded and drops the bead.
	h.tick()
	h.assertDroppedUnpushed(id)
	if evs := h.beadEvents(id, events.RunEnded); len(evs) != 1 || evs[0].Run != runID || evs[0].Detail != "stopped: the lead asked to drop it" {
		t.Errorf("run.ended events after recover = %+v; want 1 for %s", evs, runID)
	}
}

// A run whose result was applied just before the drop request leaves a PR;
// the drop closes it.
func TestE2EDropAfterRunFinished(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Finished", "f.txt", "f\n")
	h.tick() // starts the run and lets it end
	h.d.reapRuns(h.ctx)
	if b := h.show(id); b.Stage() == beads.StageImplement || h.gh.find("1") == nil {
		t.Fatalf("the run's result was not applied: stage %s", b.Stage())
	}
	h.request(id)
	h.tick()
	h.assertDropped(id)
}

// A claim left by a dispatcher that died holds a drop-requested bead:
// recover frees it, applying nothing, and the same tick drops the bead.
func TestE2EDropDeadClaim(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Orphan", "o.txt", "o\n")
	if err := h.bd.Claim(h.ctx, id, "factory-20261201T000000Z-dead00"); err != nil {
		t.Fatal(err)
	}
	h.request(id)
	h.tick()
	h.assertDroppedUnpushed(id)
	if recs := h.records(id); len(recs) != 0 {
		t.Errorf("records written for the dead run: %+v", recs)
	}
	if len(h.be.specs) != 0 {
		t.Errorf("%d runs started", len(h.be.specs))
	}
}

// A dependent the move table cannot take out of the queue, here one set
// aside by hand while queued, fails the drop: the dropped bead stays open and
// blocks it, so nothing starts it, and the lead hears why.
func TestE2EDropRefusedDependentKeepsItBlocked(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Base", "b.txt", "b\n")
	dep, err := h.bd.Create(h.ctx, "eric", "Set aside", "task", "2", "test bead", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, dep, "eric", beads.Update{Add: []string{beads.StageImplement, beads.SetAside}}); err != nil {
		t.Fatal(err)
	}
	h.request(id)
	h.tick()
	h.tick()
	if b := h.show(id); b.Status == beads.StatusClosed {
		t.Errorf("dropped bead closed while %s builds on it as it stands", dep)
	}
	if b := h.show(dep); b.Stage() != beads.StageImplement || b.Assignee != "" {
		t.Errorf("dependent: stage %q, assignee %q; want it left queued and unclaimed", b.Stage(), b.Assignee)
	}
	if len(h.be.specs) != 0 {
		t.Errorf("%d runs started", len(h.be.specs))
	}
	if texts := h.n.texts(); !strings.Contains(texts, "Your drop failed") || !strings.Contains(texts, dep) {
		t.Errorf("lead not told why, naming %s:\n%s", dep, texts)
	}
	want := "Needs you\n  drop failed " + id + ` "Base": the factory tries again each tick; look at why (factory logs)` + "\n"
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, want) {
		t.Errorf("status does not open with the failed drop:\n%s", st)
	}
}

type dependentStore struct{ completionStore }

func (s dependentStore) Blocks(context.Context, string) ([]beads.Bead, error) {
	return []beads.Bead{*s.bead}, nil
}

func TestUnreadyDependentsGuardMiss(t *testing.T) {
	dep := &beads.Bead{ID: "dep", Title: "Queued", Status: beads.StatusOpen, Labels: []string{beads.StageImplement}}
	r := &Repo{
		BD:  dependentStore{completionStore{bead: dep, updateErr: beads.ErrGuard}},
		Log: events.Open(t.TempDir(), "demo"),
	}
	got, err := new(Dispatcher).unreadyDependents(t.Context(), r, &beads.Bead{ID: "base"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`Left as it is (implement open): dep "Queued"`, "Re-plan or drop them."}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A drop takes stage:implement off the beads it blocks that nothing has
// started, so closing it does not make them ready on work that never landed,
// and leaves a started one as it is; the drop notice names both.
func TestE2EDropUnreadiesDependents(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Base", "b.txt", "b\n")
	dependent := func(title string) string {
		t.Helper()
		dep, err := h.bd.Create(h.ctx, "eric", title, "task", "2", "test bead", []string{id})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.bd.Update(h.ctx, dep, "eric", beads.Update{Add: []string{beads.StageImplement, pipeline.Refined,
			beadtype.RiskLabel("security"), beadtype.ApprovedLabel("security")}}); err != nil {
			t.Fatal(err)
		}
		return dep
	}
	queued, started := dependent("Queued"), dependent("Started")
	if err := h.bd.Update(h.ctx, started, "eric", beads.Update{Status: "in_progress", Assignee: beads.Ptr("eric")}); err != nil {
		t.Fatal(err)
	}
	h.request(id)
	h.tick()
	h.assertDroppedUnpushed(id)
	if b := h.show(queued); b.Status != "open" || b.Stage() != "" || b.Has(pipeline.Refined) || b.Has(beadtype.ApprovedLabel("security")) {
		t.Errorf("unstarted dependent: status %s, labels %v; want open with no stage, to be shaped and approved again", b.Status, b.Labels)
	}
	if b := h.show(started); b.Status != "in_progress" || b.Assignee != "eric" || b.Stage() != beads.StageImplement {
		t.Errorf("started dependent: status %s, assignee %q, stage %q; want it left as it was", b.Status, b.Assignee, b.Stage())
	}
	if len(h.be.specs) != 0 {
		t.Errorf("%d runs started", len(h.be.specs))
	}
	// The put-back is on record, read back from the file, for a retry of the
	// drop; the dependent left as it was is not.
	log := events.Open(h.r.Path, "t")
	if !log.Seen(queued, events.BeadUnreadied, id) {
		t.Errorf("no %s event for %s from the drop of %s", events.BeadUnreadied, queued, id)
	}
	if log.Seen(started, events.BeadUnreadied, id) {
		t.Errorf("%s event for %s, which was left as it was", events.BeadUnreadied, started)
	}
	var notice string
	for _, m := range strings.Split(h.n.texts(), "\n---\n") {
		if strings.Contains(m, "🗑 Dropped") {
			notice = html.UnescapeString(m)
		}
	}
	for _, want := range []string{"Not ready any more, as it builds on this: " + queued, "Left as it is (implement in_progress, held by eric): " + started} {
		if !strings.Contains(notice, want) {
			t.Errorf("drop notice lacks %q:\n%s", want, notice)
		}
	}
}

// A drop that stopped after putting a dependent back, before closing the
// bead, still names that dependent when the next tick finishes it; a
// dependent that never had a stage is still left out.
func TestE2EDropRetryNamesPutBackDependents(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Base", "b.txt", "b\n")
	dependent := func(title string) string {
		t.Helper()
		dep, err := h.bd.Create(h.ctx, "eric", title, "task", "2", "test bead", []string{id})
		if err != nil {
			t.Fatal(err)
		}
		return dep
	}
	putBack, neverStaged := dependent("Put back"), dependent("Never staged")
	// What the first try left: the stage gone and its record.
	if err := h.r.Log.Add(events.Event{Bead: putBack, Event: events.BeadUnreadied, Detail: id}); err != nil {
		t.Fatal(err)
	}
	h.request(id)
	h.tick()
	h.assertDroppedUnpushed(id)
	var notice string
	for _, m := range strings.Split(h.n.texts(), "\n---\n") {
		if strings.Contains(m, "🗑 Dropped") {
			notice = html.UnescapeString(m)
		}
	}
	if want := "Not ready any more, as it builds on this: " + putBack; !strings.Contains(notice, want) {
		t.Errorf("drop notice lacks %q:\n%s", want, notice)
	}
	if strings.Contains(notice, neverStaged) {
		t.Errorf("drop notice names %s, which never had a stage:\n%s", neverStaged, notice)
	}
}

// A drop whose label strip fails leaves the bead open with its request, so
// the next tick retries it: the bead ends closed with no pipeline labels, and
// is logged as dropped once.
func TestE2EDropRetriedAfterStripFails(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Strip", "s.txt", "s\n")
	// The wrapper fails the first update that takes stage:implement off.
	flag := filepath.Join(t.TempDir(), "fail-strip")
	bin := filepath.Join(t.TempDir(), "bd")
	body := "#!/bin/sh\nif [ -f " + flag + " ]; then up=; for a; do [ \"$a\" = update ] && up=1; " +
		"[ -n \"$up\" ] && [ \"$a\" = " + beads.StageImplement + " ] && { rm -f " + flag + "; echo 'database is locked' >&2; exit 1; }; done; fi\nexec bd \"$@\"\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h.setBD(&beads.Client{Dir: h.repo, Bin: bin})
	h.request(id)
	h.tick()
	if exists(flag) {
		t.Fatal("the strip was never tried")
	}
	if b := h.show(id); b.Status == "closed" || !b.Has(beads.DropRequested) || b.Stage() != beads.StageImplement {
		t.Fatalf("after the failed strip: status %s, labels %v; want open with its stage and request", b.Status, b.Labels)
	}
	h.tick()
	h.assertDroppedUnpushed(id)
	if n := h.closedEvents(id, "dropped"); n != 1 {
		t.Errorf("%d dropped events, want 1", n)
	}
}

// A drop of a bead whose PR was closed on GitHub, which carries no request,
// keeps its stage while bd close fails, so the next tick retries it: the bead
// ends closed with no pipeline labels, and is logged as dropped once.
func TestE2EPRClosedDropRetriedAfterCloseFails(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Closed")
	// The wrapper fails the first bd close.
	flag := filepath.Join(t.TempDir(), "fail-close")
	bin := filepath.Join(t.TempDir(), "bd")
	body := "#!/bin/sh\nif [ -f " + flag + " ]; then for a; do [ \"$a\" = close ] && { rm -f " + flag +
		"; echo 'database is locked' >&2; exit 1; }; done; fi\nexec bd \"$@\"\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h.setBD(&beads.Client{Dir: h.repo, Bin: bin})
	h.gh.mu.Lock()
	h.gh.find("1").state = "CLOSED"
	h.gh.mu.Unlock()
	h.tick()
	if exists(flag) {
		t.Fatal("the close was never tried")
	}
	if b := h.show(id); b.Status == "closed" || b.Stage() == "" {
		t.Fatalf("after the failed close: status %s, labels %v; want open with its stage", b.Status, b.Labels)
	}
	h.tick()
	h.assertDropped(id)
	if n := h.closedEvents(id, "dropped"); n != 1 {
		t.Errorf("%d dropped events, want 1", n)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// An escalation leads with the proposal and offers OK, Stop and Tell me
// more; without a recorded question only Stop is left.
func TestEscalatedButtons(t *testing.T) {
	q := &contract.Question{ID: "1", Proposal: "I'll keep it small.", Ask: "Which?",
		Options: []contract.Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	cases := []struct {
		name   string
		q      *contract.Question
		qid    string
		line   string
		labels []string
	}{
		{"question", q, "1", "I'll keep it small. OK?", []string{"OK", "Stop", "Tell me more"}},
		{"no question", nil, "", "no question was recorded", []string{"Stop"}},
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
				if o.Label == "Stop" && o.Data != answerData("t", id, c.qid, "stop") {
					t.Errorf("Stop sends %q", o.Data)
				}
			}
			if !slices.Equal(labels, c.labels) {
				t.Fatalf("buttons %v, want %v", labels, c.labels)
			}
		})
	}
}

// factory drop writes the same request as /drop and says when the
// dispatcher carries it out; status shows the bead as dropping until it
// closes, and a second factory drop says it is already dropped.
func TestE2EFactoryDrop(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Dropped")
	msg, err := Drop(h.ctx, h.r, id, "")
	if err != nil || !strings.Contains(msg, "processes the request when factory run starts") {
		t.Fatalf("Drop = %q, %v", msg, err)
	}
	if b := h.show(id); b.Status == "closed" || !b.Has(beads.DropRequested) {
		t.Fatalf("Drop did more or less than write the request: %+v", b)
	}
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, "dropping  "+id) {
		t.Errorf("status does not show the bead dropping:\n%s", st)
	}
	f, err := Lock()
	if err != nil {
		t.Fatal(err)
	}
	msg, err = Drop(h.ctx, h.r, id, "")
	f.Close()
	if err != nil || !strings.Contains(msg, "processes the request on its next tick") {
		t.Fatalf("Drop with the dispatcher running = %q, %v", msg, err)
	}
	h.tick()
	h.assertDropped(id)
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); strings.Contains(st, id) {
		t.Errorf("status still lists the dropped bead:\n%s", st)
	}
	if msg, err := Drop(h.ctx, h.r, id, ""); err != nil || !strings.Contains(msg, "already dropped") {
		t.Fatalf("Drop after the drop = %q, %v", msg, err)
	}
	if got := h.beadEvents(id, events.DropRequested); len(got) != 1 || got[0].Detail != beads.StageMerge {
		t.Errorf("drop.requested events = %+v, want 1 at %s", got, beads.StageMerge)
	}
	for _, e := range h.beadEvents(id, events.BeadFiled) {
		if strings.Contains(e.Detail, beads.DropRequested) {
			t.Errorf("drop request was logged as bead.filed: %+v", e)
		}
	}
}

// factory drop on a merged bead writes nothing, says it is too late and is
// no error; only a bead it cannot read is.
func TestE2EFactoryDropClosed(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Merged", "m.txt", "m\n")
	h.until("merged", 20, h.closed(id))
	if msg, err := Drop(h.ctx, h.r, id, ""); err != nil || !strings.Contains(msg, "already merged: too late") {
		t.Fatalf("Drop = %q, %v", msg, err)
	}
	if b := h.show(id); b.Has(beads.DropRequested) {
		t.Errorf("Drop wrote a request on a closed bead: %v", b.Labels)
	}
	if got := h.beadEvents(id, events.DropRequested); len(got) != 0 {
		t.Errorf("Drop on a closed bead logged drop.requested: %+v", got)
	}
	if msg, err := Drop(h.ctx, h.r, id+"-missing", ""); err == nil {
		t.Errorf("Drop of a missing bead = %q, want an error", msg)
	}
}

// A bead waiting on the lead that the lead asked to drop is listed as
// dropping, not as a question to answer.
func TestE2EStatusDroppingInsteadOfNeedsYou(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Asks", "a.txt", "a\n")
	rec := runrec.Write{Run: "r1", Mode: "new", Outcome: "needs-human", Started: time.Now(), Ended: time.Now(),
		Question: &contract.Question{Proposal: "Split it.", Ask: "Split it?",
			Options: []contract.Option{{Choice: "yes", Consequence: "two"}, {Choice: "no", Consequence: "one"}}, Pick: "A", Why: "small"}}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Drop(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	if strings.Contains(st, "answer "+id) || !strings.Contains(st, "dropping  "+id) {
		t.Errorf("status = \n%s", st)
	}
}

// A deferred bead the lead asked to drop shows as dropping too: the tick
// drops it, though status lists no other deferred bead.
func TestE2EStatusDroppingDeferred(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Later", "l.txt", "l\n")
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: "deferred"}); err != nil {
		t.Fatal(err)
	}
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); strings.Contains(st, id) {
		t.Fatalf("status lists a deferred bead with no drop request:\n%s", st)
	}
	if _, err := Drop(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); !strings.Contains(st, "dropping  "+id) {
		t.Errorf("status = \n%s", st)
	}
}

// mergePaths are the ways the dispatcher asks GitHub to merge a PR.
var mergePaths = []struct {
	name   string
	queued bool
	act    func(h *harness, v pipeline.View)
}{
	{"merge", false, func(h *harness, v pipeline.View) {
		h.d.merge(h.ctx, h.r, v, pipeline.Merge{Method: h.gh.rules.MergeMethods[0], Head: v.PR.HeadRefOid}, events.MergePending)
	}},
	{"enqueue", true, func(h *harness, v pipeline.View) {
		h.d.enqueue(h.ctx, h.r, v, pipeline.Enqueue{Method: h.gh.rules.MergeMethods[0], Head: v.PR.HeadRefOid})
	}},
}

// dropCheckFailed is what the dispatcher logs, after the repo and bead, when
// it cannot read a bead just before a merge or a run start.
const dropCheckFailed = "skipping its merge or run start, cannot read the bead: "

// unreadableBead fails every single-bead read and counts the claims.
type unreadableBead struct {
	beadStore
	err    error
	claims int
}

func (s *unreadableBead) Show(context.Context, string) (*beads.Bead, error) { return nil, s.err }

func (s *unreadableBead) Claim(ctx context.Context, id, assignee string) error {
	s.claims++
	return s.beadStore.Claim(ctx, id, assignee)
}

// mergeCounter counts the merges asked of GitHub.
type mergeCounter struct {
	GitHub
	merges int
}

func (g *mergeCounter) Merge(ctx context.Context, n int, method, head string) error {
	g.merges++
	return g.GitHub.Merge(ctx, n, method, head)
}

// factory drop can write its request after a tick listed the bead; a
// merge, or a merge queue's enqueue, reads the bead again and leaves the PR
// to the drop.
func TestMergeSkipsDropRequestedAfterSnapshot(t *testing.T) {
	for _, c := range mergePaths {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.readyToMerge("Late request")
			v, err := h.r.observe(h.ctx, h.show(id), true)
			if err != nil || v.PR == nil {
				t.Fatalf("observe: %v, PR %v", err, v.PR)
			}
			h.request(id)
			if v.Bead.Has(beads.DropRequested) {
				t.Fatal("the snapshot already has the request")
			}
			main, _ := h.gh.git("rev-parse", "main")
			h.gh.mu.Lock()
			h.gh.queued = c.queued
			h.gh.mu.Unlock()
			c.act(h, v)
			h.gh.mu.Lock()
			queues := h.gh.queues
			h.gh.mu.Unlock()
			if queues != 0 {
				t.Errorf("GitHub asked to queue the merge %d times", queues)
			}
			if st := h.gh.find("1").state; st != "OPEN" {
				t.Fatalf("PR state %s, want OPEN", st)
			}
			if now, _ := h.gh.git("rev-parse", "main"); now != main {
				t.Errorf("main moved from %s to %s", main, now)
			}
			if log := h.out.String(); strings.Contains(log, dropCheckFailed) {
				t.Errorf("read error logged for a bead that was read:\n%s", log)
			}
			h.tick()
			h.assertDropped(id)
		})
	}
}

// A bead that cannot be read just before its merge is not merged, and the
// log says why.
func TestMergeSkipsUnreadableBead(t *testing.T) {
	for _, c := range mergePaths {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.readyToMerge("Unreadable")
			v, err := h.r.observe(h.ctx, h.show(id), true)
			if err != nil || v.PR == nil {
				t.Fatalf("observe: %v, PR %v", err, v.PR)
			}
			gh := &mergeCounter{GitHub: h.gh}
			h.r.GH = gh
			h.setBD(&unreadableBead{beadStore: h.bd, err: errors.New("database is locked")})
			h.gh.mu.Lock()
			h.gh.queued = c.queued
			h.gh.mu.Unlock()
			c.act(h, v)
			if gh.merges != 0 {
				t.Errorf("GitHub asked to merge %d times", gh.merges)
			}
			if log, want := h.out.String(), "t "+id+": "+dropCheckFailed+"database is locked\n"; !strings.Contains(log, want) {
				t.Errorf("log lacks %q:\n%s", want, log)
			}
		})
	}
}

// factory drop can write its request after a tick listed a ready bead;
// startRun reads the bead again and starts no run, so the next tick drops it.
func TestStartRunSkipsDropRequestedAfterSnapshot(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Late request", "late.txt", "late\n")
	b := h.show(id)
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	h.request(id)
	if b.Has(beads.DropRequested) {
		t.Fatal("the snapshot already has the request")
	}
	h.d.startRun(h.ctx, h.r, b, pipeline.Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5"}, s)
	if n := len(h.d.liveRuns()); n != 0 {
		t.Fatalf("%d live runs, want none", n)
	}
	if n := len(h.be.specs); n != 0 {
		t.Errorf("%d runs started", n)
	}
	if got := h.starts(id, "implement-bead new"); len(got) != 0 {
		t.Errorf("run.started logged: %v", got)
	}
	if b := h.show(id); b.Status != "open" || b.Assignee != "" {
		t.Fatalf("bead %s, assignee %q; want open and unclaimed", b.Status, b.Assignee)
	}
	if log := h.out.String(); strings.Contains(log, dropCheckFailed) {
		t.Errorf("read error logged for a bead that was read:\n%s", log)
	}
	h.tick()
	h.assertDroppedUnpushed(id)
}

// A bead that cannot be read just before its run starts is neither claimed
// nor run, and the log says why.
func TestStartRunSkipsUnreadableBead(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Unreadable", "unreadable.txt", "unreadable\n")
	b := h.show(id)
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	bd := &unreadableBead{beadStore: h.bd, err: errors.New("database is locked")}
	h.setBD(bd)
	h.d.startRun(h.ctx, h.r, b, pipeline.Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5"}, s)
	if bd.claims != 0 {
		t.Errorf("bead claimed %d times", bd.claims)
	}
	if n := len(h.d.liveRuns()); n != 0 {
		t.Errorf("%d live runs, want none", n)
	}
	if n := len(h.be.specs); n != 0 {
		t.Errorf("%d runs started", n)
	}
	if got := h.starts(id, "implement-bead new"); len(got) != 0 {
		t.Errorf("run.started logged: %v", got)
	}
	if log, want := h.out.String(), "t "+id+": "+dropCheckFailed+"database is locked\n"; !strings.Contains(log, want) {
		t.Errorf("log lacks %q:\n%s", want, log)
	}
}

// factory drop on a stage:implement bead logs drop.requested (never
// bead.filed, even across ticks before the drop closes), and the closed bead
// keeps non-pipeline labels while losing stage: and drop-requested.
func TestE2EDropStripsLabelsAndLogsRequest(t *testing.T) {
	h := newHarness(t, 1, false)
	h.r.Log.First = time.Now().Add(-time.Hour)
	id := h.bead("Drop me", "d.txt", "d\n")
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{"area:cli"}}); err != nil {
		t.Fatal(err)
	}
	// Pause the factory so the first tick notices the bead without claiming it.
	if _, err := Pause(h.d.Control, h.d.Repos, true); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if got := h.beadEvents(id, events.BeadFiled); len(got) != 1 {
		t.Fatalf("after first tick: %d bead.filed events (%+v), want 1", len(got), got)
	}
	// Hold the bead by hand so a tick sees drop-requested before the drop closes it.
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: "in_progress", Assignee: beads.Ptr("eric")}); err != nil {
		t.Fatal(err)
	}
	if _, err := Drop(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if got := h.beadEvents(id, events.DropRequested); len(got) != 1 || got[0].Detail != beads.StageImplement {
		t.Errorf("drop.requested = %+v, want 1 at %s", got, beads.StageImplement)
	}
	if got := h.beadEvents(id, events.BeadFiled); len(got) != 1 {
		t.Errorf("bead.filed after drop request = %+v, want only the original 1", got)
	}
	// Release the hand claim; the next tick drops the bead and strips pipeline labels.
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: "open", Assignee: beads.Ptr("")}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.assertDroppedUnpushed(id)
	b := h.show(id)
	if !b.Has("area:cli") {
		t.Errorf("dropped bead lost non-pipeline label area:cli: %v", b.Labels)
	}
	if got := h.beadEvents(id, events.BeadFiled); len(got) != 1 {
		t.Errorf("bead.filed after drop = %+v, want only the original 1", got)
	}
}

// A queued bead whose blocker is still open cannot start however many slots
// are free, so status counts it as waiting on a dependency, apart from the
// beads waiting for a slot.
func TestE2EStatusQueuedOnDependency(t *testing.T) {
	h := newHarness(t, 1, false)
	blocker, err := h.bd.Create(h.ctx, "eric", "Blocker", "task", "2", "test bead", nil)
	if err != nil {
		t.Fatal(err)
	}
	h.bead("Free", "f.txt", "f\n")
	dep, err := h.bd.Create(h.ctx, "eric", "Blocked", "task", "2", "test bead", []string{blocker})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, dep, "eric", beads.Update{Add: []string{beads.StageImplement}}); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	for _, want := range []string{"  1 more bead(s) waiting for an agent slot\n", "  1 bead(s) waiting on a dependency\n"} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
}

// A queued bead whose area a blocked bead's PR holds waits on that bead, not
// on an agent slot.
func TestE2EStatusQueuedOnArea(t *testing.T) {
	h := newHarness(t, 1, false)
	holder := h.bead("Holder", "h.txt", "h\n", "area:ui")
	if err := h.bd.Update(h.ctx, holder, "eric", beads.Update{Status: "blocked", Add: []string{beads.StageReview}, Remove: []string{beads.StageImplement}}); err != nil {
		t.Fatal(err)
	}
	h.bead("Waiter", "w.txt", "w\n", "area:ui")
	h.bead("Free", "f.txt", "f\n", "area:api")
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	for _, want := range []string{"  1 more bead(s) waiting for an agent slot\n", "  1 bead(s) waiting on area:ui, held by " + holder} {
		if !strings.Contains(st, want) {
			t.Errorf("status lacks %q:\n%s", want, st)
		}
	}
}

// A bead that waits on an open bead is dropped: its own links to open beads
// go, its link to a closed bead stays (factory-e5fo).
func TestE2EDropBlockedBead(t *testing.T) {
	h := newHarness(t, 0, true)
	open, err := h.bd.Create(h.ctx, "eric", "Still open", "task", "2", "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	done, err := h.bd.Create(h.ctx, "eric", "Already done", "task", "2", "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Close(h.ctx, done, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	id, err := h.bd.Create(h.ctx, "eric", "Waits on both", "task", "2", "x", []string{open, done})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Drop(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	h.until("the bead closed", 5, h.closed(id))
	deps, err := h.bd.Deps(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if want := []beads.Dep{{DependsOn: done, Type: "blocks"}}; !slices.Equal(deps, want) {
		t.Errorf("deps %+v, want %+v", deps, want)
	}
	if b := h.show(open); b.Status != beads.StatusOpen {
		t.Errorf("the bead it waited on is %s, want open", b.Status)
	}
}

// A drop whose cleanup fails is retried on the next tick, not again in the
// tick that dropped the bead.
func TestE2EFailedDropCleanupWaitsForNextTick(t *testing.T) {
	h := newHarness(t, 1, false)
	id, err := h.bd.Create(h.ctx, "eric", "Drop me", "task", "2", "test bead", nil)
	if err != nil {
		t.Fatal(err)
	}
	wt := h.handedOver(id)
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beads.DropRequested}}); err != nil {
		t.Fatal(err)
	}
	free := stuck(t, wt)
	h.tick()
	if h.show(id).Status != "closed" {
		t.Fatalf("the bead was not dropped:\n%s", h.out.String())
	}
	if !strings.Contains(h.out.String(), id+": cleanup: ") {
		t.Errorf("the drop's failed cleanup was not logged:\n%s", h.out.String())
	}
	if strings.Contains(h.out.String(), id+": cleanup of a closed bead") {
		t.Errorf("the cleanup was retried in the tick that dropped the bead:\n%s", h.out.String())
	}

	h.tick()
	if n := strings.Count(h.out.String(), id+": cleanup of a closed bead"); n != 1 {
		t.Errorf("the next tick retried the cleanup %d times, want 1:\n%s", n, h.out.String())
	}
	free()
	h.tick()
	if exists(wt) {
		t.Error("the dropped bead's clone is still there")
	}
	if out := run(t, h.repo, "git", "branch", "--list", "bead/"+id); out != "" {
		t.Errorf("the dropped bead's branch is still there: %s", out)
	}
}

// A drop request with no seen value has no guard, so it writes no status: a
// status read before a worker claimed the bead would undo the claim. A
// second request has nothing left to write.
func TestRequestDropUnguardedWritesNoStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		seen   bool
		want   []string // the update's flags, nil for no update
	}{
		{"first request", nil, false, []string{"--add-label"}},
		{"repeated request", []string{beads.DropRequested}, false, nil},
		{"first request, seen", nil, true, []string{"--if-assignee", "--if-status", "--status", "--add-label"}},
		{"repeated request, seen", []string{beads.DropRequested}, true, []string{"--if-assignee", "--if-status", "--status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			argsFile := filepath.Join(dir, "update.args")
			b := beads.Bead{ID: "b-1", Title: "Claimed meanwhile", Type: "task", Status: beads.StatusOpen, Labels: tc.labels}
			raw, err := json.Marshal([]beads.Bead{b})
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "bd")
			script := "#!/bin/sh\n" +
				"case \"$1\" in\n" +
				"  show) cat <<'EOF'\n" + string(raw) + "\nEOF\n;;\n" +
				"  update) printf '%s\\n' \"$@\" > " + strconv.Quote(argsFile) + " ;;\n" +
				"  *) echo \"unexpected bd command: $*\" >&2; exit 1 ;;\n" +
				"esac\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			r := &Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "demo")}
			seen := ""
			if tc.seen {
				seen = pipeline.Hash(&b)
			}
			if _, _, _, err := requestDrop(t.Context(), r, b.ID, seen, func(*beads.Bead) bool { return false }); err != nil {
				t.Fatal(err)
			}
			var flags []string
			if got, err := os.ReadFile(argsFile); err == nil {
				for _, a := range strings.Split(strings.TrimSpace(string(got)), "\n") {
					if strings.HasPrefix(a, "--") {
						flags = append(flags, a)
					}
				}
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if !slices.Equal(flags, tc.want) {
				t.Errorf("update flags = %v, want %v", flags, tc.want)
			}
		})
	}
}

type dropDuringMerge struct {
	GitHub
	drop func()
}

func (m dropDuringMerge) Merge(ctx context.Context, number int, method, head string) error {
	m.drop()
	return m.GitHub.Merge(ctx, number, method, head)
}

type mergeDuringDrop struct {
	beadStore
	merge func()
}

func (m mergeDuringDrop) Update(ctx context.Context, id, actor string, u beads.Update) error {
	if slices.Contains(u.Add, beads.DropRequested) {
		m.merge()
	}
	return m.beadStore.Update(ctx, id, actor, u)
}

func TestMergeAndDropOrder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		dropFirst bool
	}{
		{"drop wins before the request is written", true},
		{"merge wins while the GitHub request is in flight", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.readyToMerge("Race")
			v, err := h.r.observe(h.ctx, h.show(id), true)
			if err != nil || v.PR == nil {
				t.Fatalf("read ready PR: %v, %v", v.PR, err)
			}
			merge := func() {
				h.d.merge(h.ctx, h.r, v, pipeline.Merge{Method: "merge", Head: v.PR.HeadRefOid}, events.MergePending)
			}
			if tc.dropFirst {
				h.r.BD = mergeDuringDrop{beadStore: h.bd, merge: merge}
				if _, err := Drop(h.ctx, h.r, id, ""); err != nil {
					t.Fatal(err)
				}
				h.tick()
				h.assertDropped(id)
				return
			}
			h.r.GH = dropDuringMerge{GitHub: h.gh, drop: func() {
				if _, err := Drop(h.ctx, h.r, id, ""); err == nil || !strings.Contains(err.Error(), "merge or another drop is in progress") {
					t.Errorf("Drop during merge = %v, want in progress", err)
				}
			}}
			merge()
			if got := h.beadEvents(id, events.DropRequested); len(got) != 0 {
				t.Errorf("Drop during merge wrote a request: %+v", got)
			}
			if msg, err := Drop(h.ctx, h.r, id, ""); err != nil || !strings.Contains(msg, "already merged") {
				t.Errorf("Drop after merge = %q, %v, want already merged", msg, err)
			}
		})
	}
}
