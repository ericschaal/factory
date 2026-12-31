package dispatch

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

func (h *harness) publishPathHolder() string {
	h.t.Helper()
	h.gh.ci = func(string, int) string { return "pending" }
	id := h.bead("Needs a decision", "shared.txt", "old", "area:first")
	state := pipeline.State{V: pipeline.StateVersion, WritePaths: []string{"estimated.txt"}}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: state}); err != nil {
		h.t.Fatal(err)
	}
	h.until("shared file published", 10, func() bool {
		return h.show(id).Stage() == beads.StageCI
	})
	hold := beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman}}
	if err := h.bd.Update(h.ctx, id, "eric", hold); err != nil {
		h.t.Fatal(err)
	}
	return id
}

func TestE2EPathScheduling(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for _, tc := range []struct {
		name    string
		path    string
		enforce bool
	}{
		{name: "shadow", path: "shared.txt"},
		{name: "enforce", path: "shared.txt", enforce: true},
		{name: "estimate still held", path: "estimated.txt", enforce: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 2, false)
			g := *h.global
			g.PathScheduling = tc.enforce
			h.d.SetGlobal(&g)
			lead := h.publishPathHolder()
			overlap := h.bead("Edit the same file", tc.path, "new", "area:second")
			independent := h.bead("Edit another file", "other.txt", "other", "area:third")
			for id, path := range map[string]string{overlap: tc.path, independent: "other.txt"} {
				state := pipeline.State{V: pipeline.StateVersion, WritePaths: []string{path}}
				if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: state}); err != nil {
					t.Fatal(err)
				}
			}

			h.until("disjoint bead starts", 10, func() bool {
				return h.show(independent).Stage() != beads.StageImplement
			})
			if !h.r.Log.Seen(overlap, events.PathOverlap, "path:"+tc.path+" held by "+lead) {
				t.Error("missing shadow observation for overlapping bead")
			}
			if !tc.enforce {
				h.until("overlapping bead starts in shadow mode", 10, func() bool {
					return h.show(overlap).Stage() != beads.StageImplement
				})
				return
			}
			if b := h.show(overlap); b.Stage() != beads.StageImplement || b.Status != beads.StatusOpen {
				t.Fatalf("overlapping bead started while PR was held for the lead, got %s %s", b.Stage(), b.Status)
			}
			status := Status(h.ctx, &g, h.d.Control, h.d.Repos, h.d.Now())
			if !strings.Contains(status, "waiting on path:"+tc.path+", held by "+lead) {
				t.Fatalf("status did not report the path reservation:\n%s", status)
			}
			if err := h.bd.Close(h.ctx, lead, "eric", "done"); err != nil {
				t.Fatal(err)
			}
			h.until("overlapping bead starts after the holder closes", 10, func() bool {
				return h.show(overlap).Stage() != beads.StageImplement
			})
		})
	}
}

func TestE2EPathHoldsLeaveRoomForAutoQueue(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	h := newHarness(t, 1, false)
	g := *h.global
	g.PathScheduling = true
	h.d.SetGlobal(&g)

	lead := h.publishPathHolder()
	queued := h.bead("Already queued for the same file", "shared.txt", "next", "area:second")
	backlog := h.bead("Backlog work for the same file", "shared.txt", "later", "area:third")
	independent := h.bead("Backlog work on another file", "other.txt", "other", "area:fourth")
	held := pipeline.State{V: pipeline.StateVersion, WritePaths: []string{"shared.txt"}}
	separate := pipeline.State{V: pipeline.StateVersion, WritePaths: []string{"other.txt"}}
	updates := map[string]beads.Update{
		queued:      {State: held},
		backlog:     {Remove: []string{beads.StageImplement}, Add: []string{beads.Ready, pipeline.Refined}, State: held},
		independent: {Remove: []string{beads.StageImplement}, Add: []string{beads.Ready, pipeline.Refined}, State: separate},
	}
	for id, u := range updates {
		if id == backlog || id == independent {
			run(t, h.repo, "bd", "update", id, "--design", "One file. Out of scope: everything else.")
		}
		if err := h.bd.Update(h.ctx, id, "eric", u); err != nil {
			t.Fatal(err)
		}
	}

	h.until("disjoint backlog bead queues and builds while the lead is deciding", 10, func() bool {
		return len(h.beadEvents(independent, events.BeadQueued)) == 1 && h.show(independent).Stage() != beads.StageImplement
	})
	if h.show(queued).Stage() != beads.StageImplement || h.show(backlog).Stage() != "" {
		t.Fatal("overlapping work advanced while the lead was deciding")
	}
	if err := h.bd.Close(h.ctx, lead, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	h.until("original queued bead builds after the hold is released", 10, func() bool {
		return h.show(queued).Stage() != beads.StageImplement
	})
}

func TestE2ERepublishReplacesObservedPaths(t *testing.T) {
	h := newHarness(t, 1, false)
	h.gh.ci = func(string, int) string { return "pending" }
	h.tweak = func(in contract.ImplementInput, s agent.Spec, out *contract.Implement) {
		if in.Mode == contract.ModeChanges {
			run(t, s.Dir, "git", "checkout", "origin/main", "--", "shared.txt")
			run(t, s.Dir, "git", "mv", "README", "GUIDE")
			run(t, s.Dir, "git", "commit", "-qm", "keep main's shared file and rename README")
			out.Tested = run(t, s.Dir, "git", "rev-parse", "HEAD")
		}
	}
	id := h.bead("Update shared file", "shared.txt", "from PR\n")
	h.until("first publication", 10, func() bool { return h.show(id).Stage() == beads.StageCI })
	first, _, err := pipeline.LoadState(h.show(id))
	if err != nil || first.Author == nil || !slices.Equal(first.ObservedPaths, []string{"shared.txt"}) {
		t.Fatalf("first publication paths %v, error %v", first.ObservedPaths, err)
	}

	writeFile(t, filepath.Join(h.repo, "shared.txt"), "from main\n")
	writeFile(t, filepath.Join(h.repo, "base-only.txt"), "from main\n")
	run(t, h.repo, "git", "add", "shared.txt", "base-only.txt")
	run(t, h.repo, "git", "commit", "-qm", "change shared file on main")
	run(t, h.repo, "git", "push", "-q", "origin", "main")
	h.until("conflict resolved and republished", 15, func() bool {
		return h.show(id).Stage() == beads.StageCI && h.headOf(id) != first.Author.Head
	})
	next, _, err := pipeline.LoadState(h.show(id))
	if err != nil || next.Author == nil || next.PR != first.PR ||
		!slices.Equal(next.ObservedPaths, []string{"GUIDE", "README"}) {
		t.Fatalf("republished PR %q paths %v, error %v", next.PR, next.ObservedPaths, err)
	}
	if got := run(t, h.repo, "git", "show", next.Author.Head+":base-only.txt"); got != "from main" {
		t.Errorf("republished branch lacks the base update, got %q", got)
	}
	h.stateIsRecords(id)
}

func TestE2EObservedPathsOnPublicationRetry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		moveBase   bool
		truncateTo int64
	}{
		{name: "merge base moved", moveBase: true},
		{name: "empty saved paths", truncateTo: 0},
		{name: "truncated saved paths", truncateTo: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			h.tweak = func(_ contract.ImplementInput, s agent.Spec, out *contract.Implement) {
				run(t, s.Dir, "git", "mv", "README", "GUIDE")
				run(t, s.Dir, "git", "commit", "-qm", "rename README")
				out.Tested = run(t, s.Dir, "git", "rev-parse", "HEAD")
			}
			id := h.bead("Publish two commits", "shared.txt", "first commit\n")
			h.tick()
			h.setBD(failingAnswerUpdate{beadStore: h.bd, err: errors.New("write unavailable")})
			h.d.reapRuns(h.ctx)
			h.setBD(h.bd)
			pr, err := h.gh.FindPR(h.ctx, "bead/"+id)
			if err != nil || pr == nil {
				t.Fatalf("publication before failed write: %v, %v", pr, err)
			}
			b := h.show(id)
			lr := h.d.runOf(h.r, b)
			if lr == nil || lr.pending == nil || len(h.records(id)) != 0 {
				t.Fatal("failed write did not leave the original claim pending")
			}

			if s, _, err := pipeline.LoadState(b); err != nil || s.PR != "" || len(s.ObservedPaths) != 0 {
				t.Fatalf("paths written before claim release: %+v, %v", s, err)
			}

			path := filepath.Join(runDir(h.r, lr.id), "paths-"+pr.HeadRefOid+".json")
			if tc.moveBase {
				// Main has taken the first commit by the time the dispatcher retries.
				run(t, h.repo, "git", "update-ref", "refs/remotes/origin/main", pr.HeadRefOid+"^")
			} else if err := os.Truncate(path, tc.truncateTo); err != nil {
				t.Fatal(err)
			}
			lr.job, _, err = loadJob(h.r, lr.id)
			if err != nil || lr.job == nil {
				t.Fatalf("reload job for retry: %v, %v", lr.job, err)
			}
			h.d.reapRuns(h.ctx)
			b = h.show(id)
			if b.Stage() != beads.StageCI || b.Status != beads.StatusOpen || b.Assignee != "" {
				t.Fatalf("after retry got %s %s assigned to %q, want unclaimed at CI", b.Stage(), b.Status, b.Assignee)
			}
			next, _, err := pipeline.LoadState(b)
			if err != nil || next.PR != pr.URL || next.Author == nil || next.Author.Head != pr.HeadRefOid {
				t.Fatalf("retried publication: %+v, %v", next, err)
			}
			if want := []string{"GUIDE", "README", "shared.txt"}; !slices.Equal(next.ObservedPaths, want) {
				t.Errorf("retry recorded paths %v, want the published diff %v", next.ObservedPaths, want)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var saved []string
			if err := json.Unmarshal(raw, &saved); err != nil || !slices.Equal(saved, next.ObservedPaths) {
				t.Errorf("saved paths %v, error %v, want %v", saved, err, next.ObservedPaths)
			}
		})
	}
}
