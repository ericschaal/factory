package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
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
			r := &Repo{Name: "demo", Path: dir, Cfg: &config.Repo{}, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) }}
			var out bytes.Buffer
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &out)
			d.Now = func() time.Time { return time.Unix(0, 0) }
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
			h.r.BD = &beads.Client{Dir: h.repo, Bin: bin}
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
				return count(all, func(b beads.Bead) bool { return b.Title == flakyBead(id).Title })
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

// tickRepo lists in_progress once at the start of the tick and queries only
// blocked for busy areas, while still treating in_progress, blocked and open
// beads past implement as holding their area busy.
func TestTickRepoBusyAreasListsBlockedOnly(t *testing.T) {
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
			writeJSON("in_progress.json", tc.inProgress)
			writeJSON("blocked.json", tc.blocked)
			writeJSON("open.json", tc.open)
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
	status=""
	label=""
	shift
	while [ $# -gt 0 ]; do
		case "$1" in
			--status) status="$2"; shift 2;;
			--label) label="$2"; shift 2;;
			*) shift;;
		esac
	done
	if [ -n "$label" ] || [ -z "$status" ]; then
		echo '[]'
		exit 0
	fi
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
			cfg.Repo.DefaultBranch = "main"
			r := &Repo{
				Name: "demo",
				Path: dir,
				Cfg:  cfg,
				BD:   &beads.Client{Dir: dir, Bin: bin},
				GH:   &fakeGitHub{mainErr: "unused"},
				Git:  &gitx.Repo{Dir: dir},
				Log:  events.Open(dir, "demo"),
			}
			var out bytes.Buffer
			d := New(&config.Global{RepoCap: 2}, []*Repo{r}, map[string]agent.Backend{"claude": &fakeBackend{}}, &fakeNotifier{}, &out)
			d.Workspace = newFakeWorkspace(t.TempDir())
			d.Now = func() time.Time { return time.Unix(0, 0) }

			d.tickRepo(context.Background(), r, &config.Control{Cap: 2})

			raw, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			var inProgressLists, blockedLists int
			var claimedUI, claimedAPI bool
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if strings.Contains(line, "--status in_progress,blocked") {
					t.Errorf("tickRepo still listed in_progress,blocked: %q", line)
				}
				if strings.HasPrefix(line, "list ") && !strings.Contains(line, "--label ") {
					switch {
					case strings.HasSuffix(line, "--status in_progress"):
						inProgressLists++
					case strings.HasSuffix(line, "--status blocked"):
						blockedLists++
					}
				}
				if strings.Contains(line, "update t-ui --claim") {
					claimedUI = true
				}
				if strings.Contains(line, "update t-api --claim") {
					claimedAPI = true
				}
			}
			if inProgressLists != 1 {
				t.Errorf("want 1 in_progress list call, got %d\ncalls:\n%s", inProgressLists, raw)
			}
			if blockedLists != 1 {
				t.Errorf("want 1 blocked list call, got %d\ncalls:\n%s", blockedLists, raw)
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

// noticeNewBeads logs bead.filed once per bead created after the log began,
// never again when its labels change, and skips beads already carrying
// drop-requested.
func TestNoticeNewBeadsLogsOnceAcrossLabelChanges(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	listPath := filepath.Join(dir, "list.json")
	writeList := func(bs []beads.Bead) {
		t.Helper()
		data, err := json.Marshal(bs)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(listPath, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "bd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat '"+listPath+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := events.Open(dir, "demo")
	log.First = now.Add(-time.Hour)
	r := &Repo{Name: "demo", Path: dir, Cfg: &config.Repo{}, BD: &beads.Client{Dir: dir, Bin: bin}, Log: log}
	d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})

	// First tick: t-1 is new; t-2 already has drop-requested before it was ever noticed.
	writeList([]beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageImplement}},
		{ID: "t-2", Title: "Dropped early", Status: "open", CreatedAt: now, Labels: []string{beads.StageImplement, beads.DropRequested}},
	})
	d.noticeNewBeads(context.Background(), r)

	// Second tick: t-1's labels change to stage:ci and then gain drop-requested.
	writeList([]beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageCI}},
	})
	d.noticeNewBeads(context.Background(), r)
	writeList([]beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageCI, beads.DropRequested}},
	})
	d.noticeNewBeads(context.Background(), r)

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

// headGitHub serves a fixed commit at main's head.
type headGitHub struct {
	GitHub
	mu   sync.Mutex
	head github.Commit
}

func (g *headGitHub) Checks(context.Context, string) (*github.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.head
	return &c, nil
}

// mainChecks counts the head's age from when this process first saw it, not
// from an old commit date, and restarts it when the head changes, also when
// the tick and the lead read it at once.
func TestMainChecksAgeFromFirstSeen(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	gh := &headGitHub{head: github.Commit{Oid: "a", CommittedAt: now.Add(-3 * time.Hour)}}
	r := &Repo{Name: "demo", Cfg: config.DefaultRepo(), GH: gh}
	age := func(at time.Time) time.Duration {
		t.Helper()
		_, _, a, err := r.mainChecks(context.Background(), at)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { age(now) })
	}
	wg.Wait()
	if a := age(now); a != 0 {
		t.Errorf("old commit seen just now: age %v, want 0", a)
	}
	if a := age(now.Add(40 * time.Minute)); a != 40*time.Minute {
		t.Errorf("same head 40m later: age %v, want 40m", a)
	}
	gh.mu.Lock()
	gh.head = github.Commit{Oid: "b", CommittedAt: now.Add(-2 * time.Hour)}
	gh.mu.Unlock()
	if a := age(now.Add(time.Hour)); a != 0 {
		t.Errorf("new head: age %v, want 0", a)
	}
}
