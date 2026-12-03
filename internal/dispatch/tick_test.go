package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
)

// flakyFollowup is the action the merge line takes once a flaky rerun
// passed at head: file the bead, then say the PR is ready to merge.
func flakyFollowup(from, head string) pipeline.WithFollowups {
	return pipeline.WithFollowups{Head: head, Then: pipeline.ReadyToMerge{Head: head},
		Beads: []pipeline.NewBead{{Title: "Fix flaky CI check: test", Type: "bug", Priority: "2", DiscoveredFrom: from, Description: "flaky"}}}
}

// A bd that cannot list or create beads holds up nothing: the action after
// the filing still runs, and the failure is logged under the repo's name.
func TestFollowupFailureStillActs(t *testing.T) {
	for _, fail := range []string{"list", "create"} {
		t.Run(fail, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bd")
			// Lists no beads, creates t-9, and fails the one command named.
			body := "#!/bin/sh\nfor a; do case $a in\n" + fail + ") echo broken >&2; exit 1;;\n" +
				"list) echo '[]'; exit 0;;\ncreate) echo t-9; exit 0;;\nesac; done\nexit 2\n"
			if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			r := &Repo{Name: "demo", Path: dir, Cfg: &config.Repo{}, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "demo")}
			var out bytes.Buffer
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &out)
			d.Now = func() time.Time { return time.Unix(0, 0) }
			v := pipeline.View{Bead: &beads.Bead{ID: "t-1", Title: "flaky"}, PR: &github.PR{URL: "pr", HeadRefOid: "h1"}}

			d.act(context.Background(), r, v, flakyFollowup("t-1", "h1"))

			if !r.Log.Seen("t-1", events.ReadyToMerge, "h1") {
				t.Errorf("the action after the failed filing did not run")
			}
			if log := out.String(); !strings.Contains(log, "demo t-1") || !strings.Contains(log, "broken") {
				t.Errorf("failure not logged with the repo name: %q", log)
			}
			// Nothing is recorded as filed, so the next tick tries again.
			if r.Log.Seen("t-1", events.BeadFiled, "follow-up at h1: Fix flaky CI check: test") {
				t.Errorf("a failed filing was recorded as filed")
			}
		})
	}
}

// A flaky bead is filed once per head: closing it while the PR waits at the
// same head does not file it again.
func TestE2EFlakyFollowupOncePerHead(t *testing.T) {
	h := newHarness(t, 1, false)
	from := h.bead("Source", "s.txt", "s\n")
	v := pipeline.View{Bead: h.show(from), PR: &github.PR{URL: "pr", HeadRefOid: "h1"}}
	flaky := func() []beads.Bead {
		t.Helper()
		all, err := h.bd.List(h.ctx, "open,closed", "")
		if err != nil {
			t.Fatal(err)
		}
		var out []beads.Bead
		for _, b := range all {
			if b.Title == "Fix flaky CI check: test" {
				out = append(out, b)
			}
		}
		return out
	}

	h.d.act(h.ctx, h.r, v, flakyFollowup(from, "h1"))
	filed := flaky()
	if len(filed) != 1 {
		t.Fatalf("want one flaky bead, got %d", len(filed))
	}
	if err := h.bd.Close(h.ctx, filed[0].ID, "eric", "looked at it"); err != nil {
		t.Fatal(err)
	}
	h.d.act(h.ctx, h.r, v, flakyFollowup(from, "h1"))
	if n := len(flaky()); n != 1 {
		t.Errorf("filed again at the same head: %d beads", n)
	}
	if !h.r.Log.Seen(from, events.ReadyToMerge, "h1") {
		t.Errorf("the action after the filing did not run")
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

			callsPath := filepath.Join(dir, "calls.log")
			bin := filepath.Join(dir, "bd")
			script := `#!/bin/sh
echo "$*" >> "` + callsPath + `"
cmd="$1"
if [ "$cmd" = "ready" ]; then
	cat "` + dir + `/ready.json"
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
