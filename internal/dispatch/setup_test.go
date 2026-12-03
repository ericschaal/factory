package dispatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/runrec"
)

// A setup past its timeout returns soon after it, and nothing it started
// lives on: the shell's sleep held the output pipe, which kept Wait blocked
// when only the shell was killed.
func TestRunSetupTimeoutKillsTheGroup(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not on PATH")
	}
	dir := t.TempDir()
	start := time.Now()
	// The shell's pid, the group's id, is written first, to check the group.
	_, err := runSetup(context.Background(), dir, "echo $$ > pgid; true; sleep 30", time.Second)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("runSetup returned after %v, want within 3s", d)
	}
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v, want a timeout", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "pgid"))
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Second); syscall.Kill(-pgid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			t.Fatalf("the setup's process group %d still has members", pgid)
		}
	}
}

// setupUntil makes the repo's setup wait until release exists, then write
// done.
func (h *harness) setupUntil() (release, done string) {
	dir := h.t.TempDir()
	release, done = filepath.Join(dir, "release"), filepath.Join(dir, "done")
	h.r.Cfg.Commands.Setup = "while [ ! -f " + release + " ]; do sleep 0.05; done; touch " + done
	return release, done
}

// tickWithin runs one tick and fails if it takes longer than max.
func (h *harness) tickWithin(max time.Duration) {
	h.t.Helper()
	ticked := make(chan struct{})
	go func() { h.d.Tick(h.ctx); close(ticked) }()
	select {
	case <-ticked:
	case <-time.After(max):
		h.t.Fatalf("the tick still runs after %v", max)
	}
}

// Setup runs on the run's own goroutine: ticks go on while it runs, and the
// run is live meanwhile, holding its slot and its claim.
func TestE2ESetupRunsOffTheTick(t *testing.T) {
	h := newHarness(t, 1, true)
	release, done := h.setupUntil()
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
	first := h.bead("First", "a.txt", "a\n")
	second := h.bead("Second", "b.txt", "b\n")

	h.tickWithin(30 * time.Second) // starts a run, whose setup waits
	live := h.d.liveIn(h.r)
	if len(live) != 1 {
		t.Fatalf("%d live runs during setup, want 1", len(live))
	}
	lr := live[0]
	id, other := first, second
	if lr.bead.ID == second {
		id, other = second, first
	}
	h.tickWithin(30 * time.Second) // with setup still running
	if b := h.show(id); b.Status != "in_progress" || b.Assignee != lr.id {
		t.Fatalf("the run's bead during setup: %s %q, want claimed by %s", b.Status, b.Assignee, lr.id)
	}
	// The tick heartbeats every live run; only the claim's holder can.
	if err := h.bd.Heartbeat(h.ctx, id, lr.id); err != nil {
		t.Errorf("heartbeat as the run during setup: %v", err)
	}
	if b := h.show(other); b.Status != "open" || b.Assignee != "" {
		t.Errorf("the other bead started while the slot's run set up: %s %q", b.Status, b.Assignee)
	}
	h.be.mu.Lock()
	started := len(h.be.specs)
	h.be.mu.Unlock()
	if started != 0 {
		t.Errorf("%d agents started before setup finished", started)
	}
	if _, err := os.Stat(done); err == nil {
		t.Fatal("setup finished before the release")
	}

	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h.until("the first bead implemented", 10, func() bool { return h.show(id).Stage() != beads.StageImplement })
	if _, err := os.Stat(done); err != nil {
		t.Errorf("the agent ran before setup finished: %v", err)
	}
}

// Time in setup does not count toward the run timeout: setup has its own.
func TestE2ESetupTimeDoesNotCountTowardTheRunTimeout(t *testing.T) {
	h := newHarness(t, 1, true)
	h.d.Timeout = time.Nanosecond
	release, _ := h.setupUntil()
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
	id := h.bead("Slow setup", "t.txt", "t\n")
	for range 3 {
		h.tickWithin(30 * time.Second)
		time.Sleep(5 * time.Millisecond)
	}
	live := h.d.liveRuns()
	if len(live) != 1 {
		t.Fatalf("%d live runs during setup, want 1", len(live))
	}
	if live[0].timedOut || live[0].active != 0 {
		t.Errorf("run during setup: timed out %v, %v counted, want neither", live[0].timedOut, live[0].active)
	}
	if n := count(h.records(id), failed); n != 0 {
		t.Errorf("%d failures recorded during setup", n)
	}
}

// A setup that fails counts as a failed run, with its output, and the next
// run gets a new worktree and runs setup again.
func TestE2ESetupFailureRetriesInANewWorktree(t *testing.T) {
	h := newHarness(t, 1, true)
	runs := filepath.Join(t.TempDir(), "runs")
	h.r.Cfg.Commands.Setup = "echo x >> " + runs + "; echo broken setup; exit 3"
	id := h.bead("Setup", "s.txt", "s\n")
	h.until("escalated", 10, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	recs := h.records(id)
	if n := count(recs, failed); n != 2 {
		t.Fatalf("%d failure records, want 2: %+v", n, recs)
	}
	if !strings.Contains(recs[0].Handoff, "broken setup") {
		t.Errorf("the failure record lacks the setup's output: %q", recs[0].Handoff)
	}
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "x") != 2 {
		t.Errorf("setup ran %d times, want once per run", strings.Count(string(b), "x"))
	}
	h.be.mu.Lock()
	defer h.be.mu.Unlock()
	if len(h.be.specs) != 0 {
		t.Errorf("%d agents started after failed setups", len(h.be.specs))
	}
}

// A run stopped during setup, by the dispatcher stopping, is put back and
// counts no failure; its worktree goes, so the next run sets up anew.
func TestE2EShutdownDuringSetup(t *testing.T) {
	h := newHarness(t, 1, true)
	release, _ := h.setupUntil()
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
	id := h.bead("Slow setup", "w.txt", "w\n")
	h.tickWithin(30 * time.Second)
	if len(h.d.liveRuns()) != 1 {
		t.Fatal("no run setting up")
	}
	stopped := make(chan struct{})
	go func() { h.d.Shutdown(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Fatal("Shutdown still waits on the setup")
	}
	b := h.show(id)
	if b.Status != "open" || b.Assignee != "" {
		t.Fatalf("the bead was not put back: %s %q", b.Status, b.Assignee)
	}
	recs := h.records(id)
	if n := count(recs, failed); n != 0 {
		t.Errorf("a stop during setup counted as %d failures", n)
	}
	if n := count(recs, func(r runrec.Doc) bool { return r.Mode == runrec.ModeInterrupted }); n != 1 {
		t.Errorf("%d interrupted records, want 1", n)
	}
	if _, err := os.Stat(h.r.Git.WorktreePath(id)); !os.IsNotExist(err) {
		t.Errorf("the half set up worktree is still there: %v", err)
	}
}
