package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/sh"
)

func TestReadyWorkspaceOriginRef(t *testing.T) {
	dir, mirror, pushed, _ := repoUpToDateWithMain(t, "published")
	base := run(t, dir, "git", "rev-parse", "origin/main")
	r := &Repo{Name: "demo", Git: &gitx.Repo{Dir: dir}, Mirror: mirror}
	ws := newFakeWorkspace(t.TempDir())
	d := &Dispatcher{Workspace: ws}

	check := func(id, want string, fresh bool) {
		t.Helper()
		head, made, err := d.readyWorkspace(t.Context(), r, id, "bead/"+id, "main", base)
		if err != nil {
			t.Fatal(err)
		}
		if head != want || made != fresh {
			t.Errorf("%s: got (%s, %v), want (%s, %v)", id, head, made, want, fresh)
		}
		if got := run(t, ws.repo(beadWS(r, id)), "git", "rev-parse", "HEAD"); got != want {
			t.Errorf("%s: workspace HEAD = %s, want %s", id, got, want)
		}
	}
	check("unpublished", base, true)
	check("published", pushed, true)
	run(t, ws.repo(beadWS(r, "published")), "git", "reset", "--hard", base)
	check("published", pushed, false)
}

func TestReadyWorkspaceUnreadableOriginRef(t *testing.T) {
	const id = "b-1"
	const branch = "bead/" + id
	const ref = "refs/remotes/origin/" + branch
	t.Setenv("GIT_DEFAULT_REF_FORMAT", "files")
	dir, mirror, _, _ := repoUpToDateWithMain(t, id)
	base := run(t, dir, "git", "rev-parse", "origin/main")
	r := &Repo{Name: "demo", Git: &gitx.Repo{Dir: dir}, Mirror: mirror}
	ws := newFakeWorkspace(t.TempDir())
	d := &Dispatcher{Workspace: ws}
	run(t, dir, "git", "update-ref", ref, "HEAD^{tree}")

	check := func() {
		t.Helper()
		_, _, err := d.readyWorkspace(t.Context(), r, id, branch, "main", base)
		if _, ok := errors.AsType[*sh.Error](err); !ok || !strings.Contains(err.Error(), ref) {
			t.Errorf("got %v, want Git failure naming %s", err, ref)
		}
	}
	check()
	if ws.exists(beadWS(r, id)) {
		t.Fatal("created a workspace despite the failed lookup")
	}
	if got := run(t, dir, "git", "for-each-ref", baseRef(id)); got != "" {
		t.Fatalf("recorded a workspace base despite the failed lookup: %s", got)
	}

	if _, err := ws.Clone(t.Context(), r, beadWS(r, id), branch, "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.Git.UpdateRef(t.Context(), baseRef(id), base); err != nil {
		t.Fatal(err)
	}
	check()
	writeFile(t, filepath.Join(dir, ".git", ref), "broken\n")
	check()
	if ws.bundles[beadWS(r, id)] != 0 {
		t.Error("harvested the existing workspace despite the failed lookup")
	}
}

func TestPrepareImplementStoppedModel(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	h := newHarness(t, 1, false)
	const model = "claude:claude-sonnet-5-5"
	stopped := &pipeline.Stopped{Model: model, Session: "s-stopped"}
	cases := []struct {
		name        string
		fresh       bool
		wantModel   string
		wantSession string
	}{
		{name: "another model takes over in existing worktree", wantModel: model, wantSession: "s-author"},
		{name: "fresh worktree drops selected session", fresh: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := h.bead(c.name, "f.txt", "x\n")
			b := h.show(id)
			if !c.fresh {
				h.workspace(id)
			}
			lr := &liveRun{
				id:   "run-" + id,
				repo: h.r,
				bead: b,
				start: pipeline.Start{
					Skill:   runrec.SkillImplement,
					Mode:    "new",
					Model:   "agy:gemini-4",
					Session: "s-author",
				},
			}
			j, files, err := h.d.prepareImplement(h.ctx, lr, pipeline.State{Stopped: stopped})
			if err != nil {
				t.Fatal(err)
			}
			if j.In.StoppedModel != c.wantModel {
				t.Errorf("StoppedModel = %q, want %q", j.In.StoppedModel, c.wantModel)
			}
			if lr.start.Session != c.wantSession {
				t.Errorf("start.Session = %q, want %q", lr.start.Session, c.wantSession)
			}
			brief := files["brief.md"]
			hasLine := strings.Contains(brief, "was stopped before it finished")
			if hasLine != (c.wantModel != "") {
				t.Errorf("brief has stopped-run line = %v, want %v:\n%s", hasLine, c.wantModel != "", brief)
			}
			if c.wantModel != "" && !strings.Contains(brief, c.wantModel) {
				t.Errorf("brief lacks stopped model %q:\n%s", c.wantModel, brief)
			}
		})
	}
}

// A workspace whose clone step failed after its volume was made has neither
// work nor session: the next run's is new, and starts a fresh session.
func TestPrepareImplementHalfMadeWorkspaceIsNew(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Half made", "f.txt", "x\n")
	b := h.show(id)
	h.ws.failClone = func(string) error { return errors.New("clone step: killed") }
	start := func() (*liveRun, error) {
		lr := &liveRun{id: "run-" + id, repo: h.r, bead: b,
			start: pipeline.Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5", Session: "s-1"}}
		_, _, err := h.d.prepareImplement(h.ctx, lr, pipeline.State{})
		return lr, err
	}
	if _, err := start(); err == nil {
		t.Fatal("the failed clone step went unnoticed")
	}
	if !h.ws.exists(beadWS(h.r, id)) {
		t.Fatal("the failed clone left no volume: the case is not set up")
	}
	h.ws.failClone = nil
	lr, err := start()
	if err != nil {
		t.Fatal(err)
	}
	if lr.start.Session != "" {
		t.Errorf("session %q; want a fresh session in the new clone", lr.start.Session)
	}
}

// applyEnv builds a Dispatcher backed by a recording fake bd script and a real
// temp git repo, so implementJob.apply is tested even without bd installed.
func applyEnv(t *testing.T, bdScript string) (*Dispatcher, *Repo, *fakeWorkspace, *fakeNotifier, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run(t, dir, "git", "init", "-q", "-b", "main", dir)
	bin := filepath.Join(t.TempDir(), "bd")
	logFile := filepath.Join(t.TempDir(), "bd.calls")
	// Capture metadata before the command returns and the client removes
	// the temporary payload.
	body := `#!/bin/sh
{
  sep=""
  prev=""
  for arg do
    if [ "$prev" = "--metadata" ]; then
      case "$arg" in
        @*) arg=$(cat "${arg#@}") ;;
      esac
    fi
    printf '%s%s' "$sep" "$arg"
    prev="$arg"
    sep=" "
  done
  printf '\n'
} >> "` + logFile + `"
` + bdScript + "\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := newFakeWorkspace(filepath.Join(t.TempDir(), "ws"))
	n := &fakeNotifier{}
	var out bytes.Buffer
	r := testRepo(&Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin},
		Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}, &config.Repo{})
	d := New(&config.Global{}, []*Repo{r}, nil, n, &out)
	d.Workspace = ws
	d.SetNow(func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) })
	return d, r, ws, n, logFile
}

func TestApplyImplementReshape(t *testing.T) {
	const (
		firstReason  = "store/sqlite.go was replaced by store/jsonfile.go"
		secondReason = "JSONStore.Save now takes a context"
	)
	t.Run("first reshape strips stage, refined and approvals in one guarded write", func(t *testing.T) {
		commentFile := filepath.Join(t.TempDir(), "comment.txt")
		script := "prev=\"\"\nfor a; do\n  if [ \"$prev\" = \"--file\" ]; then cp \"$a\" " + commentFile + "; fi\n  prev=\"$a\"\ndone\nexit 0"
		d, r, ws, n, logFile := applyEnv(t, script)
		var out bytes.Buffer
		d.Out = &out
		if err := ws.Make(context.Background(), beadWS(r, "b-1")); err != nil {
			t.Fatal(err)
		}
		lr := &liveRun{id: "factory-r1", repo: r,
			bead: &beads.Bead{ID: "b-1", Title: "Stale spec", Status: beads.StatusInProgress, Assignee: "factory-r1",
				Labels: []string{beads.StageImplement, pipeline.Refined, beadtype.ApprovedLabel("security")}},
			start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
			started: d.Now().Add(-time.Minute)}
		j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: "b-1"}},
			out: contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeReshape, Reshape: firstReason}}}
		if err := j.apply(context.Background(), d, lr, lr.bead, pipeline.State{}); err != nil {
			t.Fatal(err)
		}
		calls, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
		if len(lines) != 2 {
			t.Fatalf("bd calls = %q, want 1 update + 1 comment", lines)
		}
		upd := lines[0]
		for _, want := range []string{"update b-1", "--if-assignee factory-r1", "--status open", "--assignee ",
			"--remove-label stage:implement", "--remove-label refined", "--remove-label approved:security", firstReason} {
			if !strings.Contains(upd, want) {
				t.Errorf("update call lacks %q:\n%s", want, upd)
			}
		}
		comment, err := os.ReadFile(commentFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(comment), firstReason) {
			t.Errorf("comment lacks reason %q:\n%s", firstReason, comment)
		}
		if ws.exists(beadWS(r, "b-1")) {
			t.Errorf("workspace not removed on reshape")
		}
		if out.Len() != 0 {
			t.Errorf("unexpected diagnostic: %s", out.String())
		}
		assertOutcomeEvent(t, r, events.Event{
			Bead: "b-1", Title: "Stale spec", Run: "factory-r1", Model: "claude:sonnet",
			Event: events.BeadReshaped, Detail: firstReason,
		})
		if len(n.sent) != 0 {
			t.Errorf("first reshape notified the lead: %+v", n.sent)
		}
	})

	t.Run("second reshape escalates naming both reasons", func(t *testing.T) {
		d, r, _, n, logFile := applyEnv(t, "exit 0")
		lr := &liveRun{id: "factory-r2", repo: r,
			bead: &beads.Bead{ID: "b-1", Title: "Stale spec", Status: beads.StatusInProgress, Assignee: "factory-r2",
				Labels: []string{beads.StageImplement, pipeline.Refined}},
			start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
			started: d.Now().Add(-time.Minute)}
		j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: "b-1"}},
			out: contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeReshape, Reshape: secondReason}}}
		if err := j.apply(context.Background(), d, lr, lr.bead, pipeline.State{Reshaped: firstReason}); err != nil {
			t.Fatal(err)
		}
		calls, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		upd := strings.Split(strings.TrimSpace(string(calls)), "\n")[0]
		for _, want := range []string{"--status blocked", "--add-label needs-human", firstReason, secondReason} {
			if !strings.Contains(upd, want) {
				t.Errorf("update call lacks %q:\n%s", want, upd)
			}
		}
		if r.Log.SeenEvent("b-1", events.BeadReshaped) {
			t.Errorf("second reshape logged bead.reshaped instead of escalating")
		}
		if !r.Log.SeenEvent("b-1", events.Escalated) || len(n.sent) != 1 {
			t.Errorf("second reshape did not escalate: sent=%d", len(n.sent))
		}
	})
}

func TestApplyImplementAlreadyDone(t *testing.T) {
	const evidence = "cli/flags.go:12 already parses --limit"
	t.Run("closes bead with evidence and cleans workspace", func(t *testing.T) {
		d, r, ws, _, logFile := applyEnv(t, "exit 0")
		var out bytes.Buffer
		d.Out = &out
		if err := ws.Make(context.Background(), beadWS(r, "b-2")); err != nil {
			t.Fatal(err)
		}
		lr := &liveRun{id: "factory-r3", repo: r,
			bead:    &beads.Bead{ID: "b-2", Title: "Add --limit", Labels: []string{beads.StageImplement}},
			start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
			started: d.Now().Add(-time.Minute)}
		j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: "b-2"}},
			out: contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAlreadyDone, AlreadyDone: evidence}}}
		if err := j.apply(context.Background(), d, lr, lr.bead, pipeline.State{}); err != nil {
			t.Fatal(err)
		}
		calls, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(calls), "close b-2 --reason Already done: "+evidence) {
			t.Errorf("bd calls lack close with evidence:\n%s", calls)
		}
		if ws.exists(beadWS(r, "b-2")) {
			t.Errorf("workspace not removed on already-done")
		}
		if out.Len() != 0 {
			t.Errorf("unexpected diagnostic: %s", out.String())
		}
		assertOutcomeEvent(t, r, events.Event{
			Bead: "b-2", Title: "Add --limit", Run: "factory-r3", Model: "claude:sonnet",
			Event: events.BeadClosed, Detail: pipeline.ClosedAlreadyDone,
		})
	})

	t.Run("lost claim closes nothing", func(t *testing.T) {
		d, r, ws, _, logFile := applyEnv(t, "for a; do [ \"$a\" = update ] && exit 13; done\nexit 0")
		if err := ws.Make(context.Background(), beadWS(r, "b-3")); err != nil {
			t.Fatal(err)
		}
		lr := &liveRun{id: "factory-r4", repo: r,
			bead:    &beads.Bead{ID: "b-3", Title: "Add --limit", Labels: []string{beads.StageImplement}},
			start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
			started: d.Now().Add(-time.Minute)}
		j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: "b-3"}},
			out: contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAlreadyDone, AlreadyDone: evidence}}}
		if err := j.apply(context.Background(), d, lr, lr.bead, pipeline.State{}); err != nil {
			t.Fatal(err)
		}
		calls, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(calls), "close ") {
			t.Errorf("closed bead after guard failure:\n%s", calls)
		}
		if !ws.exists(beadWS(r, "b-3")) {
			t.Errorf("removed workspace after guard failure")
		}
		if r.Log.SeenEvent("b-3", events.BeadClosed) {
			t.Errorf("logged bead.closed after guard failure")
		}
	})
}

func TestApplyImplementCannotReproduce(t *testing.T) {
	const tried = "ran the steps on main at a86ccf8: the list paginates at 20"
	d, r, ws, _, logFile := applyEnv(t, "exit 0")
	var out bytes.Buffer
	d.Out = &out
	if err := ws.Make(context.Background(), beadWS(r, "b-4")); err != nil {
		t.Fatal(err)
	}
	lr := &liveRun{id: "factory-r5", repo: r,
		bead:    &beads.Bead{ID: "b-4", Title: "List ignores --limit", Type: "bug", Labels: []string{beads.StageImplement}},
		start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
		started: d.Now().Add(-time.Minute)}
	j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: "b-4", Type: "bug"}},
		out: contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeCannotReproduce, CannotReproduce: tried}}}
	if err := j.apply(context.Background(), d, lr, lr.bead, pipeline.State{}); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "close b-4 --reason Cannot reproduce: "+tried) {
		t.Errorf("bd calls lack close with what was tried:\n%s", calls)
	}
	if ws.exists(beadWS(r, "b-4")) {
		t.Errorf("workspace not removed on cannot-reproduce")
	}
	if out.Len() != 0 {
		t.Errorf("unexpected diagnostic: %s", out.String())
	}
	assertOutcomeEvent(t, r, events.Event{
		Bead: "b-4", Title: "List ignores --limit", Run: "factory-r5", Model: "claude:sonnet",
		Event: events.BeadClosed, Detail: pipeline.ClosedCannotReproduce,
	})
}

func TestApplyImplementHandedUp(t *testing.T) {
	const difficulty = "lock ordering spans two packages"
	d, r, ws, _, logFile := applyEnv(t, "exit 0")
	var out bytes.Buffer
	d.Out = &out
	if err := ws.Make(context.Background(), beadWS(r, "b-5")); err != nil {
		t.Fatal(err)
	}
	lr := &liveRun{id: "factory-r6", repo: r,
		bead: &beads.Bead{ID: "b-5", Title: "Fix lock order", Status: beads.StatusInProgress, Assignee: "factory-r6",
			Labels: []string{beads.StageImplement, pipeline.Refined}},
		start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
		started: d.Now().Add(-time.Minute)}
	j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: "b-5"}},
		out: contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAdvanced, Advanced: difficulty}}}
	if err := j.apply(context.Background(), d, lr, lr.bead, pipeline.State{}); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"update b-5", "--if-assignee factory-r6", "--status open", "--assignee ", "--add-label " + beads.TierAdvanced} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("bd calls lack %q:\n%s", want, calls)
		}
	}
	if !ws.exists(beadWS(r, "b-5")) {
		t.Errorf("workspace removed on hand-up")
	}
	if out.Len() != 0 {
		t.Errorf("unexpected diagnostic: %s", out.String())
	}
	assertOutcomeEvent(t, r, events.Event{
		Bead: "b-5", Title: "Fix lock order", Run: "factory-r6", Model: "claude:sonnet",
		Event: events.HandedUp, Detail: difficulty,
	})
}

func TestApplyImplementEventWriteFailure(t *testing.T) {
	cases := []struct {
		name         string
		runID        string
		bead         beads.Bead
		outcome      contract.Outcome
		wantEvent    string
		wantBDSubstr []string
		wantWSKept   bool
	}{
		{
			name:  "handed up",
			runID: "factory-up",
			bead: beads.Bead{ID: "b-10", Title: "Fix lock order", Status: beads.StatusInProgress, Assignee: "factory-up",
				Labels: []string{beads.StageImplement, pipeline.Refined}},
			outcome:      contract.Outcome{Kind: contract.OutcomeAdvanced, Advanced: "lock ordering spans two packages"},
			wantEvent:    events.HandedUp,
			wantBDSubstr: []string{"update b-10", "--add-label " + beads.TierAdvanced},
			wantWSKept:   true,
		},
		{
			name:  "first reshape",
			runID: "factory-rs",
			bead: beads.Bead{ID: "b-11", Title: "Stale spec", Status: beads.StatusInProgress, Assignee: "factory-rs",
				Labels: []string{beads.StageImplement, pipeline.Refined}},
			outcome:      contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "store/sqlite.go was replaced"},
			wantEvent:    events.BeadReshaped,
			wantBDSubstr: []string{"update b-11", "--remove-label stage:implement", "comment b-11"},
		},
		{
			name:  "already done",
			runID: "factory-ad",
			bead: beads.Bead{ID: "b-12", Title: "Add --limit", Status: beads.StatusInProgress, Assignee: "factory-ad",
				Labels: []string{beads.StageImplement}},
			outcome:      contract.Outcome{Kind: contract.OutcomeAlreadyDone, AlreadyDone: "cli/flags.go:12 already parses --limit"},
			wantEvent:    events.BeadClosed,
			wantBDSubstr: []string{"close b-12 --reason Already done: cli/flags.go:12 already parses --limit"},
		},
		{
			name:  "cannot reproduce",
			runID: "factory-cr",
			bead: beads.Bead{ID: "b-13", Title: "List ignores --limit", Type: "bug", Status: beads.StatusInProgress, Assignee: "factory-cr",
				Labels: []string{beads.StageImplement}},
			outcome:      contract.Outcome{Kind: contract.OutcomeCannotReproduce, CannotReproduce: "paginates at 20 on main"},
			wantEvent:    events.BeadClosed,
			wantBDSubstr: []string{"close b-13 --reason Cannot reproduce: paginates at 20 on main"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, r, ws, _, logFile := applyEnv(t, "exit 0")
			var out bytes.Buffer
			d.Out = &out
			if err := ws.Make(context.Background(), beadWS(r, tc.bead.ID)); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
				t.Fatal(err)
			}
			b := tc.bead
			lr := &liveRun{id: tc.runID, repo: r, bead: &b,
				start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
				started: d.Now().Add(-time.Minute)}
			j := &implementJob{
				In:  contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: b.ID, Type: b.Type}},
				out: contract.Implement{Outcome: tc.outcome},
			}
			if err := j.apply(context.Background(), d, lr, lr.bead, pipeline.State{}); err != nil {
				t.Fatalf("apply failed when event log is unwritable: %v", err)
			}
			calls, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.wantBDSubstr {
				if !strings.Contains(string(calls), want) {
					t.Errorf("bd calls lack %q:\n%s", want, calls)
				}
			}
			if got := ws.exists(beadWS(r, b.ID)); got != tc.wantWSKept {
				t.Errorf("workspace exists = %v, want %v", got, tc.wantWSKept)
			}
			assertOutcomeEventDiagnostic(t, out.String(), r.Name, b.ID, tc.runID, tc.wantEvent, events.Path(r.Path))
		})
	}
}

func assertOutcomeEvent(t *testing.T, r *Repo, want events.Event) {
	t.Helper()
	evs, err := r.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	var matched []events.Event
	for _, ev := range evs {
		if ev.Event == want.Event {
			matched = append(matched, ev)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("events with name %q = %+v, want 1", want.Event, matched)
	}
	got := matched[0]
	if got.Bead != want.Bead || got.Title != want.Title || got.Run != want.Run ||
		got.Model != want.Model || got.Detail != want.Detail {
		t.Errorf("event %q = %+v, want bead=%q title=%q run=%q model=%q detail=%q",
			want.Event, got, want.Bead, want.Title, want.Run, want.Model, want.Detail)
	}
	if got.Mode != "" || got.Link != "" || got.Usage != nil || got.Pricing != nil {
		t.Errorf("event %q carried extra run fields: mode=%q link=%q usage=%v pricing=%v",
			want.Event, got.Mode, got.Link, got.Usage, got.Pricing)
	}
}

func assertOutcomeEventDiagnostic(t *testing.T, output, repo, bead, runID, eventName, logPath string) {
	t.Helper()
	marker := "record " + eventName + ":"
	var matched []string
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		if strings.Contains(line, marker) {
			matched = append(matched, line)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("lines matching %q = %d, want 1:\n%s", marker, len(matched), output)
	}
	for _, want := range []string{repo + " " + bead, runID, eventName, logPath, syscall.EISDIR.Error()} {
		if !strings.Contains(matched[0], want) {
			t.Errorf("diagnostic %q missing %q", matched[0], want)
		}
	}
}

// A run prepared as soon as an answer reopens the bead finds the answer
// in metadata, even before its event and comment are written.
func TestPrepareImplementRightAfterAnAnswer(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Ask first", "q.txt", "q\n")
	h.tweak = func(_ contract.ImplementInput, s agent.Spec, out *contract.Implement) {
		runEnv(t, s.Dir, s.Env, "git", "reset", "-q", "--hard", "HEAD~1") // an escalation commits nothing
		out.Outcome.Kind, out.Tested = "escalate", ""
		out.Outcome.Question = &contract.Question{Proposal: "I'll drop criterion 1.", Ask: "Drop it?",
			Options: []contract.Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	}
	h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	h.r.onAnswerWritten = func(id string) {
		b, s, err := h.r.read(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		lr := &liveRun{id: "run-" + id, repo: h.r, bead: b,
			start: pipeline.Start{Skill: runrec.SkillImplement, Mode: "new", Model: "agy:gemini-4"}}
		j, _, err := h.d.prepareImplement(h.ctx, lr, s)
		if err != nil {
			t.Fatal(err)
		}
		if len(j.In.Answers) != 1 || j.In.Answers[0].Text != "Go with A: drop criterion 1." {
			t.Errorf("the run prepared after the bead reopened has answers %+v", j.In.Answers)
		}
		if len(h.beadEvents(id, events.Answered)) != 0 {
			t.Error("answer event written before the update hook")
		}
	}
	if _, err := Answer(h.ctx, h.r, id, "Go with A: drop criterion 1."); err != nil {
		t.Fatal(err)
	}
}

// An unavailable event log cannot prevent an answer from being saved to
// a bead that already stores its answer history in metadata.
func TestAnswerCommitsWhenEventLogIsUnavailable(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Ask first", "q.txt", "q\n")
	h.tweak = func(_ contract.ImplementInput, s agent.Spec, out *contract.Implement) {
		runEnv(t, s.Dir, s.Env, "git", "reset", "-q", "--hard", "HEAD~1") // an escalation commits nothing
		out.Outcome.Kind, out.Tested = "escalate", ""
		out.Outcome.Question = &contract.Question{Proposal: "I'll drop criterion 1.", Ask: "Drop it?",
			Options: []contract.Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	}
	h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	_, initial, err := h.r.read(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	initial.LeadAnswers = []contract.LeadAnswer{}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{State: initial}); err != nil {
		t.Fatal(err)
	}
	log := events.Path(h.r.Path)
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(log, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Answer(h.ctx, h.r, id, "Go with A: drop criterion 1."); err != nil {
		t.Fatal(err)
	}
	b, s, err := h.r.read(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != beads.StatusOpen || b.Has(beads.NeedsHuman) {
		t.Errorf("after the answer: status %s, labels %v", b.Status, b.Labels)
	}
	got, err := h.r.answers(id, s)
	if err != nil || len(got) != 1 || got[0].Text != "Go with A: drop criterion 1." || got[0].QuestionID == "" {
		t.Errorf("answers from metadata: %+v, %v", got, err)
	}
}

type discoveredBeadStore struct {
	beadStore
	beads   []beads.Bead
	listAll bool
	lists   int
	filed   []beads.Spec
	failAt  int
	failErr error
}

func (s *discoveredBeadStore) List(_ context.Context, status, _ string) ([]beads.Bead, error) {
	s.lists++
	if status != beads.StatusAll {
		return nil, fmt.Errorf("unexpected status %q", status)
	}
	s.listAll = true
	return slices.Clone(s.beads), nil
}

func (s *discoveredBeadStore) File(_ context.Context, _ string, spec beads.Spec) (string, error) {
	if s.failErr != nil && len(s.filed)+1 == s.failAt {
		return "", s.failErr
	}
	s.filed = append(s.filed, spec)
	return fmt.Sprintf("demo-new-%d", len(s.filed)), nil
}

func TestFileDiscoveredReportOrderAndReuse(t *testing.T) {
	t.Parallel()
	t.Run("report order, reuse and newly filed records", func(t *testing.T) {
		t.Parallel()
		store := &discoveredBeadStore{
			beads: []beads.Bead{
				{ID: "demo-1", Title: "Source bead", Status: beads.StatusOpen},
				{
					ID:           "demo-closed-linked",
					Title:        "Closed Linked",
					Status:       beads.StatusClosed,
					Dependencies: []beads.Dep{{Type: "discovered-from", DependsOn: "demo-1"}},
				},
				{ID: "demo-closed-unrelated", Title: "Closed Unrelated", Status: beads.StatusClosed},
				{
					ID:           "demo-open-other",
					Title:        "Open Other Source",
					Status:       beads.StatusOpen,
					Dependencies: []beads.Dep{{Type: "discovered-from", DependsOn: "demo-other"}},
				},
				{ID: "demo-clash-1", Title: "Colliding Repo", Status: beads.StatusOpen},
				{ID: "demo-clash-2", Title: "colliding repo", Status: beads.StatusClosed},
				{ID: "demo-known-repo", Title: "Known Over Repo", Status: beads.StatusOpen},
				{ID: "demo-earlier", Title: "Renamed away", Status: beads.StatusOpen},
			},
		}
		path := t.TempDir()
		r := &Repo{Name: "demo", Path: path, BD: store, Log: events.Open(path, "demo")}
		d := &Dispatcher{Out: io.Discard}
		known := map[string]string{
			"known over repo": "demo-known-wins",
			"earlier bead":    "demo-earlier",
		}
		specs := []contract.BeadSpec{
			{
				Title:       "First New",
				Type:        "bug",
				Priority:    1,
				Description: "Found while working",
				Criteria:    []string{"First criterion", "Second criterion"},
				Design:      "Fix in internal/dispatch",
			},
			{Title: "closed linked", Type: "task", Priority: 2, Description: "reused from closed bead linked to source"},
			{Title: "closed unrelated", Type: "bug", Priority: 1, Description: "unrelated closed bead is ignored"},
			{Title: "open other source", Type: "task", Priority: 2, Description: "reused from open bead of another source"},
			{Title: "KNOWN OVER REPO", Type: "task", Priority: 2, Description: "earlier round wins over repo"},
			{Title: "first new", Type: "bug", Priority: 1, Description: "duplicate reported in different case"},
			{Title: "COLLIDING REPO", Type: "chore", Priority: 3, Description: "reuses open bead over unrelated closed"},
			{Title: "Second New", Type: "task", Priority: 2, Description: "Second newly filed bead"},
			{Title: "Earlier Bead", Type: "chore", Priority: 3, Description: "reuses earlier round after rename"},
		}

		ids, filed, err := d.fileDiscovered(t.Context(), r, "demo-1", specs, known)
		if err != nil {
			t.Fatal(err)
		}
		if !store.listAll || store.lists != 1 {
			t.Fatalf("List called %d times with StatusAll=%v, want once with StatusAll", store.lists, store.listAll)
		}
		wantIDs := []string{
			"demo-new-1",
			"demo-closed-linked",
			"demo-new-2",
			"demo-open-other",
			"demo-known-wins",
			"demo-new-1",
			"demo-clash-1",
			"demo-new-3",
			"demo-earlier",
		}
		if !slices.Equal(ids, wantIDs) {
			t.Errorf("ids = %v, want %v", ids, wantIDs)
		}
		wantFiled := []runrec.Filed{
			{Title: "First New", ID: "demo-new-1"},
			{Title: "closed unrelated", ID: "demo-new-2"},
			{Title: "Second New", ID: "demo-new-3"},
		}
		if !slices.Equal(filed, wantFiled) {
			t.Errorf("filed = %+v, want %+v", filed, wantFiled)
		}
		if len(store.filed) != 3 {
			t.Fatalf("File called %d times, want 3: %+v", len(store.filed), store.filed)
		}
		first := store.filed[0]
		if first.Source != beadtype.FollowUp || first.Title != "First New" || first.Type != "bug" ||
			first.Priority != 1 || first.Description != "Found while working" ||
			first.Acceptance != "- [ ] First criterion\n- [ ] Second criterion\n" ||
			first.Design != "Fix in internal/dispatch" ||
			!slices.Equal(first.Deps, []string{beadtype.DiscoveredFrom("demo-1")}) {
			t.Errorf("first filed spec = %+v", first)
		}
		evs, err := r.Log.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 3 || evs[0].Bead != "demo-new-1" || evs[0].Event != events.BeadFiled ||
			evs[1].Bead != "demo-new-2" || evs[1].Event != events.BeadFiled ||
			evs[2].Bead != "demo-new-3" || evs[2].Event != events.BeadFiled {
			t.Errorf("events = %+v, want three bead.filed events for newly filed beads", evs)
		}
	})

	t.Run("failed filing aborts without recording or emitting event", func(t *testing.T) {
		t.Parallel()
		fileErr := errors.New("bd file failed")
		store := &discoveredBeadStore{failAt: 2, failErr: fileErr}
		path := t.TempDir()
		r := &Repo{Name: "demo", Path: path, BD: store, Log: events.Open(path, "demo")}
		d := &Dispatcher{Out: io.Discard}
		specs := []contract.BeadSpec{
			{Title: "First New", Type: "task", Priority: 2, Description: "succeeds"},
			{Title: "Second New", Type: "task", Priority: 2, Description: "fails"},
			{Title: "second new", Type: "task", Priority: 2, Description: "would reuse if recorded prematurely"},
		}
		ids, filed, err := d.fileDiscovered(t.Context(), r, "demo-1", specs, nil)
		if !errors.Is(err, fileErr) {
			t.Fatalf("err = %v, want %v", err, fileErr)
		}
		if ids != nil || filed != nil {
			t.Errorf("got ids=%v filed=%v on error, want nil", ids, filed)
		}
		evs, err := r.Log.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 || evs[0].Bead != "demo-new-1" {
			t.Errorf("events = %+v, want only first bead event", evs)
		}
	})

	t.Run("unrelated closed bead does not suppress filing recurring bug", func(t *testing.T) {
		t.Parallel()
		store := &discoveredBeadStore{
			beads: []beads.Bead{
				{ID: "demo-1", Title: "Source bead", Status: beads.StatusOpen},
				{ID: "demo-old", Title: "Recurring crash", Status: beads.StatusClosed},
			},
		}
		path := t.TempDir()
		r := &Repo{Name: "demo", Path: path, BD: store, Log: events.Open(path, "demo")}
		d := &Dispatcher{Out: io.Discard}
		specs := []contract.BeadSpec{
			{
				Title:       "Recurring crash",
				Type:        "bug",
				Priority:    1,
				Description: "Crashes again on empty input.",
				Criteria:    []string{"Handle empty input without panic"},
				Design:      "Guard empty slice before indexing.",
			},
			{
				Title:       "recurring crash",
				Type:        "bug",
				Priority:    1,
				Description: "Duplicate report in the same run.",
			},
		}

		ids, filed, err := d.fileDiscovered(t.Context(), r, "demo-1", specs, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantIDs := []string{"demo-new-1", "demo-new-1"}
		if !slices.Equal(ids, wantIDs) {
			t.Errorf("ids = %v, want %v", ids, wantIDs)
		}
		wantFiled := []runrec.Filed{{Title: "Recurring crash", ID: "demo-new-1"}}
		if !slices.Equal(filed, wantFiled) {
			t.Errorf("filed = %+v, want %+v", filed, wantFiled)
		}
		if len(store.filed) != 1 {
			t.Fatalf("File called %d times, want 1: %+v", len(store.filed), store.filed)
		}
		if !slices.Equal(store.filed[0].Deps, []string{beadtype.DiscoveredFrom("demo-1")}) {
			t.Errorf("filed Deps = %q, want [%q]", store.filed[0].Deps, beadtype.DiscoveredFrom("demo-1"))
		}
		evs, err := r.Log.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 || evs[0].Bead != "demo-new-1" || evs[0].Event != events.BeadFiled ||
			evs[0].Title != "Recurring crash" || evs[0].Detail != "discovered in demo-1" {
			t.Errorf("events = %+v, want one bead.filed event for demo-new-1", evs)
		}
	})

	t.Run("empty specs skips list", func(t *testing.T) {
		t.Parallel()
		store := &discoveredBeadStore{}
		r := &Repo{Name: "demo", Path: t.TempDir(), BD: store}
		d := &Dispatcher{Out: io.Discard}
		ids, filed, err := d.fileDiscovered(t.Context(), r, "demo-1", nil, nil)
		if err != nil || ids != nil || filed != nil || store.lists != 0 {
			t.Fatalf("empty specs: ids=%v filed=%v err=%v lists=%d", ids, filed, err, store.lists)
		}
	})
}
