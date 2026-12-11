package dispatch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
)

func TestPrepareImplementStoppedModel(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	h := newHarness(t, 1, false)
	cases := []struct {
		name        string
		fresh       bool
		session     string
		stopped     *pipeline.Stopped
		wantModel   string
		wantSession string
	}{
		{
			name:      "another model takes over in existing worktree",
			fresh:     false,
			session:   "",
			stopped:   &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel: "claude:claude-sonnet-5-5",
		},
		{
			name:        "resumes author session instead of stopped session",
			fresh:       false,
			session:     "s-author",
			stopped:     &pipeline.Stopped{Model: "agy:gemini-4", Session: "s-stopped"},
			wantModel:   "agy:gemini-4",
			wantSession: "s-author",
		},
		{
			name:        "resumes stopped session",
			fresh:       false,
			session:     "s-1",
			stopped:     &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel:   "",
			wantSession: "s-1",
		},
		{
			name:      "fresh worktree with fresh session",
			fresh:     true,
			session:   "",
			stopped:   &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel: "",
		},
		{
			name:        "fresh worktree drops stopped session",
			fresh:       true,
			session:     "s-1",
			stopped:     &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel:   "",
			wantSession: "",
		},
		{
			name:      "no stopped run",
			fresh:     false,
			session:   "",
			stopped:   nil,
			wantModel: "",
		},
		{
			name:      "stopped run without model",
			fresh:     false,
			session:   "",
			stopped:   &pipeline.Stopped{Session: "s-1"},
			wantModel: "",
		},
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
					Session: c.session,
				},
			}
			j, files, err := h.d.prepareImplement(h.ctx, lr, pipeline.State{Stopped: c.stopped})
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
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logFile + "\n" + bdScript + "\n"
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
		if !r.Log.Seen("b-1", events.BeadReshaped, firstReason) {
			t.Errorf("no bead.reshaped event logged")
		}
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
		if !r.Log.Seen("b-2", events.BeadClosed, pipeline.ClosedAlreadyDone) {
			t.Errorf("no bead.closed (already done) event logged")
		}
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
	if !r.Log.Seen("b-4", events.BeadClosed, pipeline.ClosedCannotReproduce) {
		t.Errorf("no bead.closed (cannot reproduce) event logged")
	}
}

// A run prepared as soon as an answer reopens the bead, before its comment
// is written, finds the answer in the bead's history: the answer is
// recorded before the bead reopens.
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
	type prepared struct {
		in  contract.ImplementInput
		err error
	}
	done := make(chan prepared, 1)
	h.r.onAnswerWritten = func(id string) {
		go func() {
			b, s, err := h.r.read(h.ctx, id)
			if err != nil {
				done <- prepared{err: err}
				return
			}
			lr := &liveRun{id: "run-" + id, repo: h.r, bead: b,
				start: pipeline.Start{Skill: runrec.SkillImplement, Mode: "new", Model: "agy:gemini-4"}}
			j, _, err := h.d.prepareImplement(h.ctx, lr, s)
			if err != nil {
				done <- prepared{err: err}
				return
			}
			done <- prepared{in: j.In}
		}()
		// Give the preparation the time to finish before the comment is written.
		time.Sleep(300 * time.Millisecond)
	}
	if _, err := Answer(h.ctx, h.r, id, "Go with A: drop criterion 1."); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if len(got.in.Answers) != 1 || got.in.Answers[0].Text != "Go with A: drop criterion 1." {
		t.Errorf("the run prepared after the bead reopened has answers %+v", got.in.Answers)
	}
}

// An answer whose event cannot be written leaves the bead waiting on the
// lead, so no run starts without it in the bead's history; once the log
// takes it, the answer goes through.
func TestAnswerNotRecordedKeepsTheBeadWaiting(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Ask first", "q.txt", "q\n")
	h.tweak = func(_ contract.ImplementInput, s agent.Spec, out *contract.Implement) {
		runEnv(t, s.Dir, s.Env, "git", "reset", "-q", "--hard", "HEAD~1") // an escalation commits nothing
		out.Outcome.Kind, out.Tested = "escalate", ""
		out.Outcome.Question = &contract.Question{Proposal: "I'll drop criterion 1.", Ask: "Drop it?",
			Options: []contract.Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	}
	h.until("escalated", 30, func() bool { return h.show(id).Has(beads.NeedsHuman) })
	log := events.Path(h.r.Path)
	kept, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	// A directory where the log file was: appending to it fails.
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(log, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Answer(h.ctx, h.r, id, "Go with A: drop criterion 1."); err == nil {
		t.Fatal("an answer that could not be recorded was taken")
	}
	if b := h.show(id); b.Status != beads.StatusBlocked || !b.Has(beads.NeedsHuman) {
		t.Fatalf("after an unrecorded answer: status %s, labels %v", b.Status, b.Labels)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, kept, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Answer(h.ctx, h.r, id, "Go with A: drop criterion 1."); err != nil {
		t.Fatal(err)
	}
	got, err := h.r.answers(id)
	if err != nil || len(got) != 1 || got[0].Text != "Go with A: drop criterion 1." {
		t.Errorf("answers after the log took it: %+v, %v", got, err)
	}
}
