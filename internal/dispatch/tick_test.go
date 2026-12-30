package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// flakyBead is the bead found once a flaky rerun passed on bead from.
func flakyBead(from string) runrec.Bead {
	return runrec.Bead{Title: "Fix flaky CI check: test", Type: "bug", Priority: 2, DiscoveredFrom: from, Description: "flaky"}
}

// A bd that cannot list or create beads holds up nothing: the beads found
// are recorded, the action after the filing still runs, and the failure is
// logged under the repo's name.
func TestFollowupFailureStillActs(t *testing.T) {
	for _, fail := range []string{"list", "create"} {
		t.Run(fail, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bd")
			// Lists no beads, creates t-9, writes anything, and fails the
			// one command named.
			body := "#!/bin/sh\nfor a; do case $a in\n" + fail + ") echo broken >&2; exit 1;;\n" +
				"list) echo '[]'; exit 0;;\ncreate) echo t-9; exit 0;;\nupdate|comment|comments) exit 0;;\nesac; done\nexit 2\n"
			if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			var recs []runrec.Doc
			r := testRepo(&Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) }}, &config.Repo{})
			var out bytes.Buffer
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &out)
			d.SetNow(func() time.Time { return time.Unix(0, 0) })
			v := pipeline.View{Bead: &beads.Bead{ID: "t-1", Title: "flaky", Status: "open"}, PR: &github.PR{URL: "pr", HeadRefOid: "h1"}}

			d.act(context.Background(), r, v, pipeline.WithFollowups{Head: "h1", Beads: []runrec.Bead{flakyBead("t-1")}, Then: pipeline.ReadyToMerge{Head: "h1"}})

			if !r.Log.Seen("t-1", events.ReadyToMerge, "h1") {
				t.Errorf("the action after the failed filing did not run")
			}
			if log := out.String(); !strings.Contains(log, "demo t-1") || !strings.Contains(log, "broken") {
				t.Errorf("failure not logged with the repo name: %q", log)
			}
			// Found, not filed: the bead stays in the state for a later tick.
			var modes []string
			for _, d := range recs {
				modes = append(modes, d.Mode)
			}
			if strings.Join(modes, " ") != runrec.ModeFound {
				t.Errorf("records %v, want only %s", modes, runrec.ModeFound)
			}
		})
	}
}

// A flaky bead whose filing fails stays in the bead's state and is filed
// on a later tick: after the bead moved on to review, or when its PR merged,
// which closes the bead only once it is filed. Filed, it leaves the state,
// so closing it does not file it again.
func TestE2EFlakyFollowupFiledLater(t *testing.T) {
	for _, after := range []string{"review", "merged"} {
		t.Run(after, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.bead("Source", "s.txt", "s\n")
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: []string{beads.StageImplement}, Add: []string{beads.StageCI}}); err != nil {
				t.Fatal(err)
			}
			flag := filepath.Join(t.TempDir(), "fail-create")
			bin := filepath.Join(t.TempDir(), "bd")
			body := "#!/bin/sh\nif [ -f " + flag + " ]; then for a; do [ \"$a\" = create ] && { echo 'database is locked' >&2; exit 1; }; done; fi\nexec bd \"$@\"\n"
			if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(flag, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			h.setBD(&beads.Client{Dir: h.repo, Bin: bin})
			view := func(pr *github.PR) pipeline.View {
				t.Helper()
				b := h.show(id)
				s, _, err := pipeline.LoadState(b)
				if err != nil {
					t.Fatal(err)
				}
				return pipeline.View{Bead: b, State: s, PR: pr}
			}
			flaky := func() int {
				t.Helper()
				all, err := h.bd.List(h.ctx, "open,closed", "")
				if err != nil {
					t.Fatal(err)
				}
				return count(all, func(b beads.Bead) bool {
					return b.Title == flakyBead(id).Title && b.Has(beadtype.SourceLabel(beadtype.FollowUp))
				})
			}
			pending := func() int { return len(view(nil).State.Found) }

			h.d.act(h.ctx, h.r, view(&github.PR{URL: "pr", HeadRefOid: "h1", State: github.PROpen}),
				pipeline.WithFollowups{Head: "h1", Beads: []runrec.Bead{flakyBead(id)},
					Then: pipeline.Move{From: beads.StageCI, To: beads.StageReview, Event: events.CIPassed, Detail: "→ review"}})
			if got := h.show(id).Stage(); got != beads.StageReview {
				t.Fatalf("stage %s, want review: a failed filing held the bead up", got)
			}
			if n, p := flaky(), pending(); n != 0 || p != 1 {
				t.Fatalf("%d filed and %d pending while bd create fails, want 0 and 1", n, p)
			}

			merged := &github.PR{URL: "pr", State: github.PRMerged, HeadRefName: "bead/" + id}
			if after == "merged" {
				h.d.act(h.ctx, h.r, view(merged), pipeline.PostMerge{})
				if b := h.show(id); b.Status == "closed" || pending() != 1 {
					t.Fatalf("closed out (%s) with a bead still to file", b.Status)
				}
			}
			if err := os.Remove(flag); err != nil {
				t.Fatal(err)
			}
			if after == "merged" {
				h.d.act(h.ctx, h.r, view(merged), pipeline.PostMerge{})
				if b := h.show(id); b.Status != "closed" {
					t.Errorf("not closed out once filed: %s", b.Status)
				}
			} else {
				h.tick()
				h.stateIsRecords(id)
			}
			if n, p := flaky(), pending(); n != 1 || p != 0 {
				t.Fatalf("%d filed and %d pending once bd create works, want 1 and 0", n, p)
			}
			if after == "review" {
				all, _ := h.bd.List(h.ctx, "open", "")
				for _, b := range all {
					if b.Title == flakyBead(id).Title {
						if err := h.bd.Close(h.ctx, b.ID, "eric", "looked at it"); err != nil {
							t.Fatal(err)
						}
					}
				}
				h.tick()
				if n := flaky(); n != 1 {
					t.Errorf("filed again after it was closed: %d beads", n)
				}
			}
		})
	}
}

// tickRepo lists the beads twice, all not closed at the start of the tick and
// open and blocked after recovery and drops (and, with a run slot free, the
// beads waiting for a replan), and treats in_progress, blocked and open beads
// past implement as holding their area busy.
func TestTickRepoListsTwiceAndHoldsBusyAreas(t *testing.T) {
	candUI := beads.Bead{ID: "t-ui", Title: "UI cand", Status: "open", Labels: []string{beads.StageImplement, "area:ui"}}
	candAPI := beads.Bead{ID: "t-api", Title: "API cand", Status: "open", Labels: []string{beads.StageImplement, "area:api"}}

	for _, tc := range []struct {
		name       string
		inProgress []beads.Bead
		blocked    []beads.Bead
		open       []beads.Bead
	}{
		{
			name:       "in_progress",
			inProgress: []beads.Bead{{ID: "t-held", Title: "Held UI", Status: "in_progress", Assignee: "manual-1", Labels: []string{beads.StageCI, "area:ui"}}},
			open:       []beads.Bead{candUI, candAPI},
		},
		{
			name:    "blocked",
			blocked: []beads.Bead{{ID: "t-wait", Title: "Blocked UI", Status: "blocked", Labels: []string{beads.StageReview, beads.NeedsHuman, "area:ui"}}},
			open:    []beads.Bead{candUI, candAPI},
		},
		{
			name: "open",
			open: []beads.Bead{
				{ID: "t-open", Title: "In-flight UI", Status: "open", Labels: []string{beads.StageCI, "area:ui"}},
				candUI,
				candAPI,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exec.LookPath("git"); err != nil {
				t.Skip("git not installed")
			}
			dir := t.TempDir()
			// Runs start only after the tick's fetch works.
			remote := filepath.Join(t.TempDir(), "remote.git")
			run(t, dir, "git", "init", "-q", "--bare", remote)
			run(t, dir, "git", "init", "-q")
			run(t, dir, "git", "remote", "add", "origin", remote)
			writeJSON := func(name string, bs []beads.Bead) {
				t.Helper()
				if bs == nil {
					bs = []beads.Bead{}
				}
				data, err := json.Marshal(bs)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			writeJSON("all.json", slices.Concat(tc.inProgress, tc.blocked, tc.open))
			writeJSON("open,blocked.json", slices.Concat(tc.open, tc.blocked))
			writeJSON("ready.json", []beads.Bead{candUI, candAPI})
			writeJSON("show-t-ui.json", []beads.Bead{candUI})
			writeJSON("show-t-api.json", []beads.Bead{candAPI})

			callsPath := filepath.Join(dir, "calls.log")
			bin := filepath.Join(dir, "bd")
			script := `#!/bin/sh
echo "$*" >> "` + callsPath + `"
cmd="$1"
if [ "$cmd" = "ready" ]; then
	cat "` + dir + `/ready.json"
	exit 0
fi
if [ "$cmd" = "show" ] && [ -f "` + dir + `/show-$2.json" ]; then
	cat "` + dir + `/show-$2.json"
	exit 0
fi
if [ "$cmd" = "list" ]; then
	status="all"
	shift
	while [ $# -gt 0 ]; do
		case "$1" in
			--status) status="$2"; shift 2;;
			*) shift;;
		esac
	done
	if [ -f "` + dir + `/${status}.json" ]; then
		cat "` + dir + `/${status}.json"
		exit 0
	fi
	echo "unexpected list status: $status" >&2
	exit 2
fi
exit 1
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			cfg := &config.Repo{Models: config.Models{Implement: config.ModelList{"claude:sonnet"}}}
			r := testRepo(&Repo{
				Name: "demo",
				Path: dir,
				BD:   &beads.Client{Dir: dir, Bin: bin},
				GH:   &fakeGitHub{mainErr: "unused"},
				Git:  &gitx.Repo{Dir: dir},
				Log:  events.Open(dir, "demo"),
			}, cfg)
			var out bytes.Buffer
			d := New(&config.Global{Cap: 2, RepoCap: 2}, []*Repo{r}, map[string]agent.Backend{"claude": &fakeBackend{}}, &fakeNotifier{}, &out)
			d.Workspace = newFakeWorkspace(t.TempDir())
			d.SetNow(func() time.Time { return time.Unix(0, 0) })

			d.tickRepo(context.Background(), r, &config.Control{})

			raw, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			var lists []string
			var claimedUI, claimedAPI bool
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if strings.HasPrefix(line, "list ") {
					lists = append(lists, line)
				}
				if strings.Contains(line, "update t-ui --claim") {
					claimedUI = true
				}
				if strings.Contains(line, "update t-api --claim") {
					claimedAPI = true
				}
			}
			want := []string{
				"list --json --brief -n 0",
				"list --json --brief -n 0 --status open,blocked",
				// A slot is free before the starts, so refinement reads the
				// backlog in full, to take turns with new builds.
				"list --json -n 0 --status open,in_progress,blocked,deferred",
				"list --json --brief -n 0 --status open,blocked,deferred --label " + beads.Replan,
			}
			if !slices.Equal(lists, want) {
				t.Errorf("lists %q, want %q", lists, want)
			}
			if claimedUI {
				t.Errorf("t-ui should not be claimed while area:ui is busy\ncalls:\n%s", raw)
			}
			if !claimedAPI {
				t.Errorf("t-api should be claimed while area:api is free\ncalls:\n%s", raw)
			}
		})
	}
}

// A tick whose ready query fails says so and starts nothing; the next tick
// asks again and starts the bead.
func TestE2EReadyFailureIsLoggedAndStartsNextTick(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Queued", "q.txt", "q\n")
	flag := filepath.Join(t.TempDir(), "fail-ready")
	writeFile(t, flag, "")
	bin := filepath.Join(t.TempDir(), "bd")
	body := "#!/bin/sh\nif [ \"$1\" = ready ] && [ -f '" + flag + "' ]; then echo 'database is locked' >&2; exit 1; fi\nexec bd \"$@\"\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	h.setBD(&beads.Client{Dir: h.repo, Bin: bin})

	h.tick()
	if b := h.show(id); b.Status != beads.StatusOpen || b.Stage() != beads.StageImplement || h.r.Log.SeenEvent(id, events.RunStarted) {
		t.Errorf("after the failed ready query: status %s, stage %s, run started %v; want the bead still queued",
			b.Status, b.Stage(), h.r.Log.SeenEvent(id, events.RunStarted))
	}
	logged := slices.ContainsFunc(strings.Split(h.out.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "t: bd ready: ") && strings.Contains(line, "database is locked")
	})
	if !logged {
		t.Errorf("failed ready query not logged with the repo, operation and error:\n%s", h.out.String())
	}

	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if !h.r.Log.SeenEvent(id, events.RunStarted) {
		t.Errorf("no run started once the ready query worked again\n%s", h.out.String())
	}
}

// handedOver gives the bead a workspace, and its branch in the host repo,
// pushed, as after a done run. It returns the workspace's folder.
func (h *harness) handedOver(id string) string {
	h.t.Helper()
	h.workspace(id)
	run(h.t, h.repo, "git", "branch", "bead/"+id, "origin/main")
	run(h.t, h.repo, "git", "push", "-q", "origin", "bead/"+id)
	return h.wsDir(id)
}

// stuck makes the folder at path impossible to remove, and returns what
// makes it removable again.
func stuck(t *testing.T, path string) func() {
	t.Helper()
	dir := filepath.Join(path, "stuck")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "file"), "x\n")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	free := func() { _ = os.Chmod(dir, 0o755) }
	t.Cleanup(free)
	return free
}

// The workspace and branches a closed bead left behind, because the cleanup
// on drop or merge failed, are removed on a later tick; one that fails again
// is tried on the next tick. A bead that is not closed keeps its workspace.
func TestE2ELeftoverWorkspaceOfClosedBeadIsCleaned(t *testing.T) {
	h := newHarness(t, 1, false)
	leftover := func(title string) string {
		t.Helper()
		id, err := h.bd.Create(h.ctx, "eric", title, "task", "2", "test bead", nil)
		if err != nil {
			t.Fatal(err)
		}
		h.handedOver(id)
		return id
	}
	closed, open := leftover("Closed"), leftover("Open")
	if err := h.bd.Close(h.ctx, closed, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	branchGone := func(id string) bool {
		t.Helper()
		return run(t, h.repo, "git", "branch", "--list", "bead/"+id) == "" &&
			run(t, h.repo, "git", "ls-remote", "--heads", "origin", "bead/"+id) == ""
	}

	// The first cleanup fails.
	free := stuck(t, h.wsDir(closed))
	h.tick()
	if !exists(h.wsDir(closed)) {
		t.Fatal("a workspace that cannot be removed was removed")
	}
	if !strings.Contains(h.out.String(), closed+": cleanup of a closed bead") {
		t.Errorf("the failed cleanup was not logged:\n%s", h.out.String())
	}

	free()
	h.tick()
	if exists(h.wsDir(closed)) {
		t.Error("the closed bead's workspace is still there")
	}
	if !branchGone(closed) {
		t.Error("the closed bead's branch is still there")
	}
	if !exists(h.wsDir(open)) || branchGone(open) {
		t.Error("the open bead's workspace or branch was removed")
	}
}

// The local and remote branch of a closed bead whose workspace is already
// gone, because the cleanup removed it but failed to delete the branch, are
// removed on a later tick. A bead that is not closed keeps its branch.
func TestE2ELeftoverBranchOfClosedBeadIsCleaned(t *testing.T) {
	h := newHarness(t, 1, false)
	leftover := func(title string) string {
		t.Helper()
		id, err := h.bd.Create(h.ctx, "eric", title, "task", "2", "test bead", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(h.handedOver(id)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	closed, open := leftover("Closed"), leftover("Open")
	if err := h.bd.Close(h.ctx, closed, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	local := func(id string) bool {
		t.Helper()
		return run(t, h.repo, "git", "branch", "--list", "bead/"+id) != ""
	}
	remote := func(id string) bool {
		t.Helper()
		return run(t, h.repo, "git", "ls-remote", "--heads", "origin", "bead/"+id) != ""
	}

	h.tick()
	if local(closed) || remote(closed) {
		t.Errorf("the closed bead's branch is still there:\n%s", h.out.String())
	}
	if !local(open) || !remote(open) {
		t.Error("the open bead's branch was removed")
	}
}

// noticeNewBeads logs bead.filed once per bead created after the log began,
// never again when its labels change, and skips beads already carrying
// drop-requested.
func TestNoticeNewBeadsLogsOnceAcrossLabelChanges(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	log := events.Open(dir, "demo")
	log.First = now.Add(-time.Hour)
	r := testRepo(&Repo{Name: "demo", Path: dir, Log: log}, &config.Repo{})
	d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})

	// First tick: t-1 is new; t-2 already has drop-requested before it was ever noticed.
	d.noticeNewBeads(r, []beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageImplement}},
		{ID: "t-2", Title: "Dropped early", Status: "open", CreatedAt: now, Labels: []string{beads.StageImplement, beads.DropRequested}},
	})

	// Second tick: t-1's labels change to stage:ci and then gain drop-requested.
	d.noticeNewBeads(r, []beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageCI}},
	})
	d.noticeNewBeads(r, []beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageCI, beads.DropRequested}},
	})

	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Bead != "t-1" || evs[0].Event != events.BeadFiled || evs[0].Detail != beads.StageImplement {
		t.Fatalf("events = %+v, want only one bead.filed for t-1 with %s", evs, beads.StageImplement)
	}
}

// A stage:merge bead that cannot be observed holds its repo's merge line:
// the lead hears once per distinct error, also across a restart, with the
// way out, and that one notice stands in for the unreadable one. A bead at
// another stage that cannot be observed sends no merge-line notice.
func TestE2EUnobservedMergeBeadTellsTheLeadOnce(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Held")
	other := h.bead("Other", "other.txt", "o\n")
	unreadable := func(id string, v int) {
		t.Helper()
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: map[string]int{"v": v}}); err != nil {
			t.Fatal(err)
		}
	}
	unreadable(id, pipeline.StateVersion+1)
	unreadable(other, pipeline.StateVersion+1)
	held := func() int { return strings.Count(h.n.texts(), "no PR in t merges until it is fixed") }

	h.tick()
	h.tick()
	if n, ev := held(), len(h.beadEvents(id, events.MergeHeld)); n != 1 || ev != 1 {
		t.Fatalf("%d merge-held notices and %d events after two ticks, want 1 and 1:\n%s", n, ev, h.n.texts())
	}
	texts := h.n.texts()
	for _, want := range []string{"[t] " + id, "unreadable state", "factory drop " + id, "bd update " + id + " --unset-metadata"} {
		if !strings.Contains(texts, want) {
			t.Errorf("notices lack %q:\n%s", want, texts)
		}
	}
	if n := strings.Count(texts, "saved progress cannot be read"); n != 1 {
		t.Errorf("%d unreadable notices, want 1, for %s alone:\n%s", n, other, texts)
	}
	if ev := len(h.beadEvents(other, events.MergeHeld)); ev != 0 {
		t.Errorf("%d merge-held events for %s at stage implement, want 0", ev, other)
	}

	h.waitRefine()                     // a round writes the log from its own goroutine
	h.r.Log = events.Open(h.repo, "t") // a restart reads the log again
	h.tick()
	if n := held(); n != 1 {
		t.Fatalf("%d merge-held notices after a restart, want 1:\n%s", n, h.n.texts())
	}

	unreadable(id, pipeline.StateVersion+2)
	h.tick()
	if n, ev := held(), len(h.beadEvents(id, events.MergeHeld)); n != 2 || ev != 2 {
		t.Errorf("%d merge-held notices and %d events after a new error, want 2 and 2:\n%s", n, ev, h.n.texts())
	}
}

// repoBehindMain creates a bare remote and local repo where bead/<id> has a
// commit branched from an older main, main has moved ahead, and an open PR
// exists on fakeGitHub.
func repoBehindMain(t *testing.T, id string) (dir, remote, prHead string, gh *fakeGitHub) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	dir = filepath.Join(root, "repo")
	run(t, root, "git", "init", "-q", "--bare", "-b", "main", remote)
	run(t, root, "git", "init", "-q", "-b", "main", dir)
	run(t, dir, "git", "config", "user.name", "Test")
	run(t, dir, "git", "config", "user.email", "test@example.com")
	writeFile(t, filepath.Join(dir, "README"), "v1\n")
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-qm", "init")
	run(t, dir, "git", "remote", "add", "origin", remote)
	run(t, dir, "git", "push", "-q", "-u", "origin", "main")

	branch := "bead/" + id
	run(t, dir, "git", "checkout", "-qb", branch)
	writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-qm", "bead work")
	prHead = run(t, dir, "git", "rev-parse", "HEAD")
	run(t, dir, "git", "push", "-q", "origin", branch)

	run(t, dir, "git", "checkout", "-q", "main")
	writeFile(t, filepath.Join(dir, "fix.txt"), "fix main\n")
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-qm", "fix main")
	run(t, dir, "git", "push", "-q", "origin", "main")
	run(t, dir, "git", "fetch", "-q", "origin")

	gh = &fakeGitHub{t: t, remote: remote, rules: github.Rules{MergeMethods: []string{"merge"}, Strict: true}}
	gh.open(branch)
	return dir, remote, prHead, gh
}

// The base can turn green while a CI fix is waiting for an author.
func TestRedPRBehindGreenMainUpdatesBranch(t *testing.T) {
	for _, stage := range []string{beads.StageCI, beads.StageReview, beads.StageChanges} {
		t.Run(stage, func(t *testing.T) {
			dir, remote, prHead, gh := repoBehindMain(t, "t-1")
			gh.ci = func(head string, _ int) string {
				if head == prHead {
					return "fail"
				}
				return "pending"
			}

			b := beads.Bead{ID: "t-1", Title: "Red behind green main", Status: "open", Labels: []string{stage}}
			if stage == beads.StageChanges {
				raw, err := json.Marshal(pipeline.State{V: pipeline.StateVersion, Changes: pipeline.ChangesCI})
				if err != nil {
					t.Fatal(err)
				}
				b.Metadata = map[string]json.RawMessage{beads.MetaKey: raw}
			}
			data, err := json.Marshal([]beads.Bead{b})
			if err != nil {
				t.Fatal(err)
			}
			listPath := filepath.Join(dir, "beads.json")
			if err := os.WriteFile(listPath, data, 0o644); err != nil {
				t.Fatal(err)
			}
			callsPath := filepath.Join(dir, "calls.log")
			bin := filepath.Join(dir, "bd")
			script := `#!/bin/sh
echo "$*" >> "` + callsPath + `"
if [ "$1" = "list" ]; then
	for a; do
		if [ "$a" = "--label" ]; then
			echo '[]'
			exit 0
		fi
	done
	cat "` + listPath + `"
	exit 0
fi
exit 1
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			cfg := defaultRepo()
			r := testRepo(&Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, GH: gh, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}, cfg)
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": &fakeBackend{}}, &fakeNotifier{}, &bytes.Buffer{})
			d.Workspace = newFakeWorkspace(t.TempDir())
			d.SetNow(func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) })

			d.tickRepo(context.Background(), r, &config.Control{})

			gh.mu.Lock()
			updates := gh.updates
			gh.mu.Unlock()
			if updates != 1 {
				t.Fatalf("gh.updates = %d, want 1", updates)
			}
			newHead := run(t, remote, "git", "rev-parse", "refs/heads/bead/t-1")
			if newHead == prHead {
				t.Fatalf("branch head did not advance past %s", prHead)
			}
			run(t, remote, "git", "merge-base", "--is-ancestor", "refs/heads/main", newHead)

			evs, err := events.Read(events.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			const wantDetail = "red on a head behind green main: merged main into the branch; CI reruns"
			var updated bool
			for _, e := range evs {
				if e.Event == events.CIFailed {
					t.Errorf("unexpected ci.failed event: %+v", e)
				}
				if e.Bead == "t-1" && e.Event == events.PRUpdated {
					updated = true
					if e.Detail != wantDetail {
						t.Errorf("pr.updated detail = %q, want %q", e.Detail, wantDetail)
					}
				}
			}
			if !updated {
				t.Errorf("no %s event logged; events = %+v", events.PRUpdated, evs)
			}

			raw, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if strings.HasPrefix(line, "update ") {
					t.Errorf("bead was updated (expected no move to stage:changes): %q", line)
				}
			}
		})
	}
}

// The merge line's own UpdateBranch keeps its existing pr.updated event detail.
func TestMergeLineUpdateBranchDetailUnchanged(t *testing.T) {
	dir, _, prHead, gh := repoBehindMain(t, "t-1")
	gh.ci = func(string, int) string { return "pass" }
	cfg := defaultRepo()
	r := testRepo(&Repo{Name: "demo", Path: dir, GH: gh, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}, cfg)
	d := New(&config.Global{Cap: 1, RepoCap: 1, AutoMerge: true}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	d.SetNow(func() time.Time { return now })

	b := &beads.Bead{ID: "t-1", Title: "Approved PR", Status: "open", Labels: []string{beads.StageMerge}}
	v, err := r.observe(context.Background(), b, true)
	if err != nil {
		t.Fatal(err)
	}
	v.Approval = pipeline.Approval{Reviewed: prHead, Since: now, Valid: true}
	v.Main = github.CI{State: github.CIPass}

	a := pipeline.MergeLine([]pipeline.View{v}, nil, d.policy(r), now)["t-1"]
	u, ok := a.(pipeline.UpdateBranch)
	if !ok || u.Reason != "" {
		t.Fatalf("MergeLine action = %#v, want UpdateBranch with empty Reason", a)
	}
	d.act(context.Background(), r, v, a)

	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	const wantDetail = "merged main into the branch; CI reruns, review holds"
	if len(evs) != 1 || evs[0].Event != events.PRUpdated || evs[0].Detail != wantDetail {
		t.Fatalf("events = %+v, want one %s with %q", evs, events.PRUpdated, wantDetail)
	}
}

func TestOwnRecord(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	d := New(&config.Global{}, nil, nil, nil, nil)
	d.SetNow(func() time.Time { return now })

	w := d.ownRecord(runrec.ModeRerun, beads.StageCI)
	wantPrefix := runrec.RunPrefix + "dispatch-20261207T123000Z-"
	if !strings.HasPrefix(w.Run, wantPrefix) {
		t.Errorf("Run = %q, want prefix %q", w.Run, wantPrefix)
	}
	if w.Mode != runrec.ModeRerun || w.Outcome != beads.StageCI {
		t.Errorf("Mode, Outcome = %q, %q; want %q, %q", w.Mode, w.Outcome, runrec.ModeRerun, beads.StageCI)
	}
	if !w.Started.Equal(now) || !w.Ended.Equal(now) {
		t.Errorf("Started, Ended = %v, %v; want %v", w.Started, w.Ended, now)
	}
}

func TestNoticeOnce(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Name: "demo", Path: dir, Log: events.Open(dir, "demo")}
	n := &fakeNotifier{}
	d := New(&config.Global{}, []*Repo{r}, nil, n, nil)
	ev := events.Event{Bead: "t-1", Title: "Task", Event: events.ReadyToMerge, Detail: "sha1"}
	notice := notify.Notice{Kind: notify.ReadyToMerge, Repo: r.Name, Bead: "t-1", Title: "Task", Line: "Ready."}

	d.noticeOnce(context.Background(), r, ev, notice)
	d.noticeOnce(context.Background(), r, ev, notice)
	if got := len(n.messages()); got != 1 {
		t.Fatalf("sent %d messages for duplicate event, want 1", got)
	}
	if got, want := n.messages()[0].Text, notice.Message().Text; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}

	ev.Detail = "sha2"
	d.noticeOnce(context.Background(), r, ev, notice)
	if got := len(n.messages()); got != 2 {
		t.Fatalf("sent %d messages after new detail, want 2", got)
	}
	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("logged %d events, want 2: %+v", len(evs), evs)
	}
}

func TestObserveAndDecide(t *testing.T) {
	dir, _, _, gh := repoBehindMain(t, "t-merge")
	gh.ci = func(string, int) string { return "pass" }
	cfg := defaultRepo()
	cfg.Models.Implement = config.ModelList{"claude:sonnet"}
	r := testRepo(&Repo{Name: "demo", Path: dir, GH: gh, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}, cfg)
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": &fakeBackend{}}, &fakeNotifier{}, &bytes.Buffer{})
	d.SetNow(func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) })

	queued := []beads.Bead{
		{ID: "t-impl", Title: "Start candidate", Status: "open", Labels: []string{beads.StageImplement}},
		{ID: "t-merge", Title: "Merge bead", Status: "open", Labels: []string{beads.StageMerge}},
		{ID: "t-bad", Title: "Unreadable merge bead", Status: "open", Labels: []string{beads.StageMerge},
			Metadata: map[string]json.RawMessage{beads.MetaKey: json.RawMessage(`"bad"`)}},
	}
	obs := d.observeAndDecide(context.Background(), r, &config.Control{}, queued, true, d.policy(r))

	if len(obs.cands) != 1 || obs.cands[0].Bead.ID != "t-impl" {
		t.Fatalf("cands = %+v, want [t-impl]", obs.cands)
	}
	if _, ok := obs.views["t-impl"]; !ok {
		t.Errorf("obs.views missing candidate t-impl")
	}
	if len(obs.merge) != 1 || obs.merge[0].Bead.ID != "t-merge" {
		t.Fatalf("merge = %+v, want [t-merge]", obs.merge)
	}
	if v, ok := obs.views["t-merge"]; !ok || v.Bead.ID != "t-merge" {
		t.Errorf("obs.views[t-merge] = (%+v, %v), want t-merge view", v, ok)
	}
	if !slices.Equal(obs.unobserved, []string{"t-bad"}) {
		t.Errorf("obs.unobserved = %v, want [t-bad]", obs.unobserved)
	}
	if !slices.Equal(d.unobservedLast[r.Name], []string{"t-bad"}) {
		t.Errorf("unobservedLast = %v, want [t-bad]", d.unobservedLast[r.Name])
	}

	// Next pass without the unreadable merge bead clears unobservedLast.
	obs = d.observeAndDecide(context.Background(), r, &config.Control{}, queued[:2], true, d.policy(r))
	if len(obs.unobserved) != 0 || len(d.unobservedLast[r.Name]) != 0 {
		t.Errorf("after clearing unreadable bead: obs.unobserved=%v unobservedLast=%v, want empty", obs.unobserved, d.unobservedLast[r.Name])
	}
}

func TestTickRepoAppliesMergeLine(t *testing.T) {
	dir, _, prHead, gh := repoBehindMain(t, "t-merge")
	gh.ci = func(string, int) string { return "pass" }
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	pr, err := gh.FindPR(context.Background(), "bead/t-merge")
	if err != nil || pr == nil {
		t.Fatalf("FindPR: %v, %v", pr, err)
	}
	rawState, err := json.Marshal(pipeline.State{
		V:  pipeline.StateVersion,
		PR: pr.URL,
		Review: pipeline.Review{
			PR:      pr.URL,
			Verdict: "merge",
			Head:    prHead,
			Since:   now,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	b := beads.Bead{
		ID:       "t-merge",
		Title:    "Approved PR",
		Status:   "open",
		Labels:   []string{beads.StageMerge},
		Metadata: map[string]json.RawMessage{beads.MetaKey: rawState},
	}
	listData, err := json.Marshal([]beads.Bead{b})
	if err != nil {
		t.Fatal(err)
	}
	listPath := filepath.Join(dir, "beads.json")
	if err := os.WriteFile(listPath, listData, 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bd")
	script := `#!/bin/sh
if [ "$1" = "list" ]; then
	for a; do
		if [ "$a" = "--label" ]; then
			echo '[]'
			exit 0
		fi
	done
	cat "` + listPath + `"
	exit 0
fi
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	r := testRepo(&Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, GH: gh, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}, defaultRepo())
	d := New(&config.Global{Cap: 1, RepoCap: 1, AutoMerge: true}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})
	d.Workspace = newFakeWorkspace(t.TempDir())
	d.SetNow(func() time.Time { return now })

	d.tickRepo(context.Background(), r, &config.Control{})

	gh.mu.Lock()
	updates := gh.updates
	gh.mu.Unlock()
	if updates != 1 {
		t.Fatalf("gh.updates = %d, want 1", updates)
	}
}

// repoUpToDateWithMain makes a repo whose bead/<id> branch has main as an
// ancestor (BaseAhead is false) and an open PR on fakeGitHub.
func repoUpToDateWithMain(t *testing.T, id string) (dir, remote, prHead string, gh *fakeGitHub) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	dir = filepath.Join(root, "repo")
	run(t, root, "git", "init", "-q", "--bare", "-b", "main", remote)
	run(t, root, "git", "init", "-q", "-b", "main", dir)
	run(t, dir, "git", "config", "user.name", "Test")
	run(t, dir, "git", "config", "user.email", "test@example.com")
	writeFile(t, filepath.Join(dir, "README"), "v1\n")
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-qm", "init")
	run(t, dir, "git", "remote", "add", "origin", remote)
	run(t, dir, "git", "push", "-q", "-u", "origin", "main")

	branch := "bead/" + id
	run(t, dir, "git", "checkout", "-qb", branch)
	writeFile(t, filepath.Join(dir, "work.txt"), "work\n")
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-qm", "bead work")
	prHead = run(t, dir, "git", "rev-parse", "HEAD")
	run(t, dir, "git", "push", "-q", "origin", branch)
	run(t, dir, "git", "fetch", "-q", "origin")

	gh = &fakeGitHub{t: t, remote: remote, rules: github.Rules{MergeMethods: []string{"merge"}, Strict: true}}
	gh.open(branch)
	return dir, remote, prHead, gh
}

// At stage ci and in the merge line, a stalled head whose base has nothing new
// is restarted with an empty commit, logging ci.restart and writing the
// restart record at the new head without bothering the lead.
func TestNoChecksEmptyCommitRestartsCI(t *testing.T) {
	for _, stage := range []string{beads.StageCI, beads.StageMerge} {
		t.Run(stage, func(t *testing.T) {
			id := "t-stalled"
			dir, remote, prHead, gh := repoUpToDateWithMain(t, id)
			gh.ci = func(string, int) string { return "none" }

			pr, err := gh.FindPR(context.Background(), "bead/"+id)
			if err != nil || pr == nil {
				t.Fatalf("FindPR: %v, %v", pr, err)
			}
			headAt, err := (&gitx.Repo{Dir: dir}).CommitTime(context.Background(), prHead)
			if err != nil {
				t.Fatal(err)
			}
			now := headAt.Add(pipeline.NoChecksAfter + time.Minute)
			state := pipeline.State{V: pipeline.StateVersion, PR: pr.URL, Updated: headAt}
			if stage == beads.StageMerge {
				state.Review = pipeline.Review{PR: pr.URL, Verdict: "merge", Head: prHead, Since: headAt}
			}
			rawState, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			b := beads.Bead{
				ID:       id,
				Title:    "Stalled PR",
				Status:   "open",
				Labels:   []string{stage},
				Metadata: map[string]json.RawMessage{beads.MetaKey: rawState},
			}
			listData, err := json.Marshal([]beads.Bead{b})
			if err != nil {
				t.Fatal(err)
			}
			listPath := filepath.Join(dir, "beads.json")
			if err := os.WriteFile(listPath, listData, 0o644); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "bd")
			script := `#!/bin/sh
if [ "$1" = "list" ]; then
	for a; do
		if [ "$a" = "--label" ]; then
			echo '[]'
			exit 0
		fi
	done
	cat "` + listPath + `"
	exit 0
fi
for a; do
	case "$a" in
	update|comment|comments)
		exit 0
		;;
	esac
done
exit 1
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			var recs []runrec.Doc
			n := &fakeNotifier{}
			r := testRepo(&Repo{
				Name: "demo", Path: dir,
				BD: &beads.Client{Dir: dir, Bin: bin}, GH: gh, Git: &gitx.Repo{Dir: dir},
				Log:      events.Open(dir, "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) },
			}, defaultRepo())
			d := New(&config.Global{Cap: 1, RepoCap: 1, AutoMerge: true}, []*Repo{r}, nil, n, &bytes.Buffer{})
			d.Workspace = newFakeWorkspace(t.TempDir())
			d.SetNow(func() time.Time { return now })

			d.tickRepo(context.Background(), r, &config.Control{})

			gh.mu.Lock()
			empties, updates := gh.emptyCommits, gh.updates
			gh.mu.Unlock()
			if empties != 1 || updates != 0 {
				t.Fatalf("emptyCommits=%d updates=%d, want 1 and 0", empties, updates)
			}

			newHead := run(t, remote, "git", "rev-parse", "refs/heads/bead/"+id)
			if newHead == prHead {
				t.Fatalf("branch head did not advance past %s", prHead)
			}
			if gotTree, wantTree := run(t, remote, "git", "rev-parse", newHead+"^{tree}"), run(t, remote, "git", "rev-parse", prHead+"^{tree}"); gotTree != wantTree {
				t.Errorf("tree = %s, want %s", gotTree, wantTree)
			}
			if parents := run(t, remote, "git", "rev-list", "--parents", "-n", "1", newHead); parents != newHead+" "+prHead {
				t.Errorf("parents = %q, want %q", parents, newHead+" "+prHead)
			}
			if msg := run(t, remote, "git", "log", "-1", "--format=%s", newHead); msg != "Start CI again" {
				t.Errorf("commit message = %q, want %q", msg, "Start CI again")
			}

			if stage == beads.StageMerge {
				run(t, dir, "git", "fetch", "-q", "origin")
				ok, err := r.Git.CleanUpdate(context.Background(), prHead, newHead, "origin/main")
				if err != nil || !ok {
					t.Errorf("CleanUpdate after empty commit = %v, %v; want true", ok, err)
				}
			}

			if len(n.messages()) != 0 {
				t.Errorf("unexpected notices to lead: %s", n.texts())
			}
			evs, err := events.Read(events.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			var restarted bool
			for _, e := range evs {
				if e.Event == events.CINone || e.Event == events.Escalated {
					t.Errorf("unexpected event %s: %+v", e.Event, e)
				}
				if e.Bead == id && e.Event == events.CIRestart {
					restarted = true
					if e.Detail != "empty commit at "+prHead {
						t.Errorf("ci.restart detail = %q, want %q", e.Detail, "empty commit at "+prHead)
					}
				}
			}
			if !restarted {
				t.Errorf("no %s event logged; events = %+v", events.CIRestart, evs)
			}
			if len(recs) != 1 || recs[0].Mode != runrec.ModeStalled || recs[0].Head != newHead || recs[0].Outcome != stage {
				t.Errorf("records = %+v, want one stalled record at %s with outcome %s", recs, newHead, stage)
			}
		})
	}
}

// In the merge line, a transient error from EmptyCommit records nothing so the
// next tick retries, while a non-transient refusal records the restart at the
// old head so the next deadline asks the lead.
func TestRestartChecksEmptyCommitErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		errText  string
		wantRecs int
	}{
		{"transient records nothing", "HTTP 502: Bad Gateway", 0},
		{"refusal records at old head", "gh: Update is not a fast forward (HTTP 422)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "t-err"
			dir, _, prHead, gh := repoUpToDateWithMain(t, id)
			gh.emptyErr = tc.errText
			pr, err := gh.FindPR(context.Background(), "bead/"+id)
			if err != nil || pr == nil {
				t.Fatalf("FindPR: %v, %v", pr, err)
			}
			bin := filepath.Join(dir, "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			var recs []runrec.Doc
			r := testRepo(&Repo{
				Name: "demo", Path: dir,
				BD: &beads.Client{Dir: dir, Bin: bin}, GH: gh, Git: &gitx.Repo{Dir: dir},
				Log:      events.Open(dir, "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) },
			}, defaultRepo())
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})
			d.SetNow(func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) })
			v := pipeline.View{
				Bead: &beads.Bead{ID: id, Title: "Err", Status: "open", Labels: []string{beads.StageMerge}},
				PR:   pr,
			}
			d.restartChecks(context.Background(), r, v, pipeline.RestartChecks{Head: prHead, Method: pipeline.RestartEmptyCommit})
			if len(recs) != tc.wantRecs {
				t.Fatalf("records = %+v, want %d", recs, tc.wantRecs)
			}
			if tc.wantRecs == 1 && (recs[0].Mode != runrec.ModeStalled || recs[0].Head != prHead) {
				t.Errorf("record = %+v, want ModeStalled at %s", recs[0], prHead)
			}
		})
	}
}

// Builds and planning rounds rotate over their own starts: a refinement
// round on a model the builds also use does not make the build model it
// rotated away from the next pick again, and a build does not shift the
// rotation of refinement.
func TestPlanningStartsApartFromBuilds(t *testing.T) {
	const a, b = "claude:a", "codex:b"
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	cfg := defaultRepo()
	cfg.Models.Implement = config.ModelList{a, b}
	cfg.Models.Plan, cfg.Models.Refine = config.ModelList{b}, config.ModelList{a, b}
	dir := t.TempDir()
	r := testRepo(&Repo{Name: "demo", Path: dir, Log: events.Open(dir, "demo")}, cfg)
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	d.SetNow(func() time.Time { return now })
	for i, e := range []events.Event{
		{Event: events.RunStarted, Model: a},
		{Event: events.RefineStarted, Model: b},
		{Event: events.RunStarted, Model: b},
		{Event: events.RefineStarted, Model: a},
	} {
		e.Time = now.Add(time.Duration(i) * time.Minute)
		if err := r.Log.Add(e); err != nil {
			t.Fatal(err)
		}
		build, _ := pipeline.PickModel(cfg.Models.Implement, nil, pipeline.ModelHistory{LastStart: d.lastStarts()})
		refine, _ := d.pickModel(&config.Control{}, cfg.Models.Refine, d.lastStartsOf(events.RefineStarted))
		wantBuild, wantRefine := []string{b, b, a, a}[i], []string{a, a, a, b}[i]
		if build != wantBuild || refine != wantRefine {
			t.Errorf("after %s on %s: build on %s, refinement on %s; want %s and %s", e.Event, e.Model, build, refine, wantBuild, wantRefine)
		}
	}
}

// Each planning role rotates over its own starts: refinement rounds on the
// audit's second model between audits do not keep the audit on its first.
func TestAuditStartsApartFromRefinement(t *testing.T) {
	const a, b = "claude:a", "codex:b"
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	cfg := defaultRepo()
	cfg.Models.Audit, cfg.Models.Refine = config.ModelList{a, b}, config.ModelList{b}
	dir := t.TempDir()
	r := testRepo(&Repo{Name: "demo", Path: dir, Log: events.Open(dir, "demo")}, cfg)
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	d.SetNow(func() time.Time { return now })
	var audits []string
	for i := range 4 {
		audit, _ := d.pickModel(&config.Control{}, cfg.Models.Audit, d.lastStartsOf(events.AuditStarted))
		audits = append(audits, audit)
		refine, _ := d.pickModel(&config.Control{}, cfg.Models.Refine, d.lastStartsOf(events.RefineStarted))
		at := now.Add(time.Duration(i) * time.Hour)
		for _, e := range []events.Event{
			{Event: events.AuditStarted, Model: audit, Time: at},
			{Event: events.RefineStarted, Model: refine, Time: at.Add(time.Minute)},
		} {
			if err := r.Log.Add(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := []string{a, b, a, b}; !slices.Equal(audits, want) {
		t.Errorf("audits on %q, want %q", audits, want)
	}
}
