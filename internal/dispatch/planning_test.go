package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestFreeSlotsAndHasFreeSlot(t *testing.T) {
	rA := &Repo{Name: "repo-a"}
	rB := &Repo{Name: "repo-b"}
	refinedBead := &beads.Bead{ID: "b-ref", Labels: []string{pipeline.Refined}}
	plainBead := &beads.Bead{ID: "b-plain"}

	cases := []struct {
		name      string
		globalCap int
		repoCap   int
		runs      map[string]*liveRun
		planning  map[string]*planningRun
		want      pipeline.Slots
		wantFree  bool
	}{
		{
			name:      "all free",
			globalCap: 3, repoCap: 2,
			want:     pipeline.Slots{Global: 3, Repo: 2},
			wantFree: true,
		},
		{
			name:      "repo cap full from live runs",
			globalCap: 3, repoCap: 1,
			runs: map[string]*liveRun{
				"r1": {repo: rA, bead: refinedBead},
			},
			want:     pipeline.Slots{Global: 2, Repo: 0},
			wantFree: false,
		},
		{
			name:      "global cap full from other repo",
			globalCap: 1, repoCap: 2,
			runs: map[string]*liveRun{
				"r1": {repo: rB, bead: refinedBead},
			},
			want:     pipeline.Slots{Global: 0, Repo: 2},
			wantFree: false,
		},
		{
			name:      "planning round in this repo consumes both",
			globalCap: 2, repoCap: 1,
			planning: map[string]*planningRun{rA.Name: {}},
			want:     pipeline.Slots{Global: 1, Repo: 0},
			wantFree: false,
		},
		{
			name:      "planning round in other repo consumes global only",
			globalCap: 2, repoCap: 1,
			planning: map[string]*planningRun{rB.Name: {}},
			want:     pipeline.Slots{Global: 1, Repo: 1},
			wantFree: true,
		},
		{
			name:      "mixed runs and planning",
			globalCap: 4, repoCap: 3,
			runs: map[string]*liveRun{
				"r1": {repo: rA, bead: refinedBead},
				"r2": {repo: rA, bead: plainBead},
			},
			planning: map[string]*planningRun{rB.Name: {}},
			want:     pipeline.Slots{Global: 1, Repo: 1},
			wantFree: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := New(&config.Global{Cap: tc.globalCap, RepoCap: tc.repoCap}, []*Repo{rA, rB}, nil, nil, nil)
			if tc.runs != nil {
				d.runs = tc.runs
			}
			if tc.planning != nil {
				d.planning = tc.planning
			}
			if got := d.freeSlots(rA); got != tc.want {
				t.Errorf("freeSlots = %+v, want %+v", got, tc.want)
			}
			if got := d.hasFreeSlot(rA); got != tc.wantFree {
				t.Errorf("hasFreeSlot = %v, want %v", got, tc.wantFree)
			}
		})
	}
}

func TestPlanningRestartsWithBriefAfterLosingSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		results []agentrun.Result
		end     pipeline.PlanningEnd
	}{
		{"no session", []agentrun.Result{{}, {Structured: []byte("{}")}}, pipeline.PlanningApplied},
		{"no session twice", []agentrun.Result{{}, {}}, pipeline.PlanningRejected},
		{"lost repair", []agentrun.Result{
			{SessionID: "original"},
			{Err: agentrun.ErrSessionNotFound, SessionID: "original", Structured: []byte("stale")},
			{Structured: []byte("{}")},
		}, pipeline.PlanningApplied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var specs []agent.Spec
			backend := planningStartFunc{start: func(_ context.Context, spec agent.Spec) (agent.Run, error) {
				specs = append(specs, spec)
				return completionRun{result: tc.results[min(len(specs), len(tc.results))-1]}, nil
			}}
			d := New(&config.Global{}, nil, map[string]agent.Backend{"codex": backend}, nil, nil)
			brief := agent.Spec{Skill: "refine-backlog", Prompt: "brief.md", JSONSchema: RefineSchema}
			_, end, err := d.planningTurns(t.Context(), "codex:model", brief, func(raw []byte, _ string) (bool, error) {
				if string(raw) != "{}" {
					t.Errorf("accepted stale output %q", raw)
				}
				return true, nil
			})
			if end != tc.end || len(specs) != len(tc.results) {
				t.Fatalf("end=%v, turns=%d, error=%v", end, len(specs), err)
			}
			last := specs[len(specs)-1]
			if last.Resume || last.SessionID != "" || last.Skill != brief.Skill || last.Prompt != brief.Prompt || last.JSONSchema != brief.JSONSchema {
				t.Errorf("last turn resumed %q with skill %q and prompt %q", last.SessionID, last.Skill, last.Prompt)
			}
		})
	}
}

func TestPlanningRepairStartFailureKeepsUsage(t *testing.T) {
	t.Parallel()
	be := planningStartFunc{start: func(_ context.Context, spec agent.Spec) (agent.Run, error) {
		if spec.Resume {
			return nil, errors.New("repair could not start")
		}
		res := agentrun.Result{SessionID: "s"}
		res.Record("actual", agentrun.Usage{Input: 30, NoPrice: true})
		return completionRun{result: res}, nil
	}}
	d := New(&config.Global{}, nil, map[string]agent.Backend{"codex": be}, nil, nil)
	res, end, err := d.planningTurns(t.Context(), "codex:model", agent.Spec{}, nil)
	if end != pipeline.PlanningStartErr || err == nil || res.Usage.Input != 30 || res.ByModel["actual"].Input != 30 {
		t.Fatalf("end %v, result %+v, error %v", end, res, err)
	}
}

func TestPlanningTurns(t *testing.T) {
	rawOK := json.RawMessage(`{"ok":true}`)
	rawBad := json.RawMessage(`{"ok":false}`)
	limitErr := &agentrun.LimitError{Model: "sonnet"}

	cases := []struct {
		name      string
		model     string
		results   []agentrun.Result
		accept    func(turn int, raw []byte, session string) (bool, error)
		wantEnd   pipeline.PlanningEnd
		wantTurns int
		wantErr   string
	}{
		{
			name:      "accepted first turn",
			model:     "claude:sonnet",
			results:   []agentrun.Result{{Structured: rawOK}},
			accept:    func(int, []byte, string) (bool, error) { return true, nil },
			wantEnd:   pipeline.PlanningApplied,
			wantTurns: 1,
		},
		{
			name:  "repaired after validation error",
			model: "claude:sonnet",
			results: []agentrun.Result{
				{Structured: rawBad},
				{Structured: rawOK},
			},
			accept: func(turn int, _ []byte, _ string) (bool, error) {
				if turn == 1 {
					return false, errors.New("bad move")
				}
				return true, nil
			},
			wantEnd:   pipeline.PlanningApplied,
			wantTurns: 2,
		},
		{
			name:  "repaired after missing result",
			model: "claude:sonnet",
			results: []agentrun.Result{
				{},
				{Structured: rawOK},
			},
			accept:    func(int, []byte, string) (bool, error) { return true, nil },
			wantEnd:   pipeline.PlanningApplied,
			wantTurns: 2,
		},
		{
			name:      "exhausts max repairs",
			model:     "claude:sonnet",
			results:   []agentrun.Result{{Structured: rawBad}},
			accept:    func(int, []byte, string) (bool, error) { return false, errors.New("still invalid") },
			wantEnd:   pipeline.PlanningRejected,
			wantTurns: pipeline.MaxRepairs + 1,
			wantErr:   "still invalid",
		},
		{
			name:    "apply error does not retry",
			model:   "claude:sonnet",
			results: []agentrun.Result{{Structured: rawOK}},
			accept:  func(int, []byte, string) (bool, error) { return true, errors.New("filing failed") },
			wantEnd: pipeline.PlanningApplyErr, wantTurns: 1, wantErr: "filing failed",
		},
		{
			name:    "killed stops immediately",
			model:   "claude:sonnet",
			results: []agentrun.Result{{Killed: true, Structured: rawOK}},
			accept:  func(int, []byte, string) (bool, error) { return false, errors.New("unexpected") },
			wantEnd: pipeline.PlanningKilled, wantTurns: 1,
		},
		{
			name:    "usage limit stops immediately",
			model:   "claude:sonnet",
			results: []agentrun.Result{{Err: limitErr}},
			accept:  func(int, []byte, string) (bool, error) { return false, errors.New("unexpected") },
			wantEnd: pipeline.PlanningLimit, wantTurns: 1,
		},
		{
			name:      "unknown backend fails to start",
			model:     "unknown:model",
			wantEnd:   pipeline.PlanningStartErr,
			wantTurns: 0,
			wantErr:   "no agent backend",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &Repo{Name: "demo"}
			be := &fakeBackend{}
			call := 0
			be.script = func(agent.Spec) script {
				i := min(call, len(tc.results)-1)
				call++
				return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
					return tc.results[i]
				}
			}
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, nil)

			acceptCalls := 0
			var gotSession string
			res, end, err := d.planningTurns(context.Background(), tc.model, agent.Spec{Skill: "refine-backlog", Prompt: "initial"},
				func(raw []byte, session string) (bool, error) {
					acceptCalls++
					gotSession = session
					return tc.accept(acceptCalls, raw, session)
				})
			if end != tc.wantEnd {
				t.Errorf("end = %v, want %v (err=%v)", end, tc.wantEnd, err)
			}
			if acceptCalls > 0 && gotSession != "session-1" {
				t.Errorf("accept session = %q, want session-1", gotSession)
			}
			if len(be.specs) != tc.wantTurns {
				t.Errorf("turns = %d, want %d", len(be.specs), tc.wantTurns)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("err = %v, want substring %q", err, tc.wantErr)
				}
			}
			if tc.wantTurns > 1 && len(be.specs) > 1 {
				if !be.specs[1].Resume || be.specs[1].SessionID != "session-1" {
					t.Errorf("repair turn spec = %+v, want Resume with session-1", be.specs[1])
				}
				if be.specs[1].Skill != "" {
					t.Errorf("repair turn skill = %q, want empty", be.specs[1].Skill)
				}
				if be.specs[1].Prompt == "initial" || be.specs[1].Prompt == "" {
					t.Errorf("repair turn prompt = %q, want repair prompt", be.specs[1].Prompt)
				}
			}
			if tc.wantEnd == pipeline.PlanningLimit {
				var got *agentrun.LimitError
				if !errors.As(res.Err, &got) {
					t.Errorf("res.Err = %v, want *agentrun.LimitError", res.Err)
				}
			}
		})
	}
}

func TestPlanningCompletionWakesOnce(t *testing.T) {
	t.Parallel()
	r := &Repo{Name: "demo"}
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, nil, nil, nil)
	for range 2 {
		finish := make(chan struct{})
		d.startPlanning(t.Context(), r, func(context.Context) { <-finish })
		run := d.planningRuns()[0]
		close(finish)
		select {
		case <-run.done:
		case <-time.After(5 * time.Second):
			t.Fatal("planning blocked while a tick was pending")
		}
	}
	if len(d.tickNow) != 1 || !d.hasFreeSlot(r) {
		t.Fatal("the planning slot was not available for an immediate tick")
	}
}

func TestStartAndStopPlanning(t *testing.T) {
	r := &Repo{Name: "demo"}
	started := make(chan struct{})
	be := &fakeBackend{script: func(agent.Spec) script {
		return func(_ context.Context, _ agent.Spec, killed <-chan struct{}) agentrun.Result {
			close(started)
			<-killed
			return agentrun.Result{Killed: true}
		}
	}}
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, nil)

	var gotEnd pipeline.PlanningEnd
	d.startPlanning(t.Context(), r, func(ctx context.Context) {
		_, gotEnd, _ = d.planningTurns(ctx, "claude:sonnet", agent.Spec{Skill: "refine-backlog"}, func([]byte, string) (bool, error) {
			return true, nil
		})
	})
	<-started
	if d.planningCount(r) != 1 || d.planningCount(nil) != 1 {
		t.Fatalf("planningCount while running: repo=%d all=%d, want 1", d.planningCount(r), d.planningCount(nil))
	}
	if err := d.stopPlanning(t.Context()); err != nil {
		t.Fatal(err)
	}
	if gotEnd != pipeline.PlanningKilled {
		t.Errorf("end = %v, want %v", gotEnd, pipeline.PlanningKilled)
	}
	if d.planningCount(r) != 0 || d.planningCount(nil) != 0 {
		t.Errorf("planningCount after stop: repo=%d all=%d, want 0", d.planningCount(r), d.planningCount(nil))
	}
}

func TestPreparePlanningWS(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	for _, tc := range []struct {
		name          string
		defaultBranch string
	}{
		{name: "host config"},
		{name: "init.defaultBranch matches", defaultBranch: "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.defaultBranch != "" {
				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "init.defaultBranch")
				t.Setenv("GIT_CONFIG_VALUE_0", tc.defaultBranch)
			}
			tmp := t.TempDir()
			remote := filepath.Join(tmp, "remote.git")
			repoDir := filepath.Join(tmp, "repo")
			other := filepath.Join(tmp, "other")
			mirror := filepath.Join(tmp, "mirror.git")

			run(t, tmp, "git", "init", "-q", "--bare", "-b", "main", remote)
			run(t, tmp, "git", "clone", "-q", remote, repoDir)
			run(t, repoDir, "git", "config", "user.name", "Test")
			run(t, repoDir, "git", "config", "user.email", "t@example.com")
			writeFile(t, filepath.Join(repoDir, "a.txt"), "one\n")
			run(t, repoDir, "git", "add", "a.txt")
			run(t, repoDir, "git", "commit", "-qm", "init")
			run(t, repoDir, "git", "push", "-q", "origin", "main")

			// Push a newer commit from another clone that the host checkout doesn't have yet.
			run(t, tmp, "git", "clone", "-q", remote, other)
			run(t, other, "git", "config", "user.name", "Test")
			run(t, other, "git", "config", "user.email", "t@example.com")
			writeFile(t, filepath.Join(other, "fresh.txt"), "fresh\n")
			run(t, other, "git", "add", "fresh.txt")
			run(t, other, "git", "commit", "-qm", "fresh")
			run(t, other, "git", "push", "-q", "origin", "main")
			freshSHA := run(t, other, "git", "rev-parse", "HEAD")

			ws := newFakeWorkspace(t.TempDir())
			cfg := &config.Repo{}
			r := testRepo(&Repo{
				Name:   "demo",
				Path:   repoDir,
				Mirror: mirror,
				Git:    &gitx.Repo{Dir: repoDir},
			}, cfg)
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, nil, nil, nil)
			d.Workspace = ws

			// Leave a stale file in the planning workspace to verify it is replaced cleanly.
			stalePath := filepath.Join(ws.RepoDir(planningWS(r)), "stale.txt")
			writeFile(t, stalePath, "stale\n")

			id, err := d.preparePlanningWS(context.Background(), r)
			if err != nil {
				t.Fatalf("preparePlanningWS: %v", err)
			}
			if id != planningWS(r) {
				t.Errorf("workspace id = %q, want %q", id, planningWS(r))
			}
			if _, err := os.Stat(stalePath); err == nil {
				t.Error("stale file survived preparePlanningWS")
			}
			if _, err := os.Stat(filepath.Join(ws.RepoDir(id), "fresh.txt")); err != nil {
				t.Errorf("fresh commit missing in planning workspace: %v", err)
			}
			if got := run(t, ws.RepoDir(id), "git", "branch", "--show-current"); got != "main" {
				t.Errorf("branch = %q, want main", got)
			}
			if got := run(t, ws.RepoDir(id), "git", "rev-parse", "HEAD"); got != freshSHA {
				t.Errorf("HEAD = %q, want %q", got, freshSHA)
			}
			if st := run(t, ws.RepoDir(id), "git", "status", "--porcelain"); st != "" {
				t.Errorf("git status not clean:\n%s", st)
			}
		})
	}
}

func TestReplanFailedUsesDispatcherNow(t *testing.T) {
	dir := t.TempDir()
	beadJSON, err := json.Marshal([]beads.Bead{{
		ID:     "t-1",
		Title:  "Replan me",
		Status: beads.StatusOpen,
		Labels: []string{beads.Replan},
	}})
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bd")
	script := "#!/bin/sh\nif [ \"$1\" = \"show\" ]; then\ncat <<'EOF'\n" + string(beadJSON) + "\nEOF\nfi\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 6, 15, 12, 34, 56, 0, time.UTC)
	var recorded runrec.Doc
	r := testRepo(&Repo{
		Name: "demo",
		Path: dir,
		BD:   &beads.Client{Dir: dir, Bin: bin},
		onRecord: func(_ string, doc runrec.Doc) {
			recorded = doc
		},
	}, &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:sonnet"}}})
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, nil, nil, nil)
	d.SetNow(func() time.Time { return fixed })

	if err := d.replanFailed(context.Background(), r, "t-1", "run-replan-1", r.Config().Models.Plan.First(), "plan did not hold"); err != nil {
		t.Fatalf("replanFailed: %v", err)
	}
	if !recorded.Started.Equal(fixed) || !recorded.Ended.Equal(fixed) {
		t.Errorf("record times = (%v, %v), want both %v", recorded.Started, recorded.Ended, fixed)
	}
}

type planningStartFunc struct {
	agent.Backend
	start func(context.Context, agent.Spec) (agent.Run, error)
}

func (b planningStartFunc) Start(ctx context.Context, spec agent.Spec) (agent.Run, error) {
	return b.start(ctx, spec)
}

func TestStopPlanningDuringStart(t *testing.T) {
	r := &Repo{Name: "demo"}
	starting := make(chan struct{})
	run := &fakeRun{done: make(chan struct{}), killed: make(chan struct{})}
	backend := planningStartFunc{start: func(ctx context.Context, _ agent.Spec) (agent.Run, error) {
		close(starting)
		<-ctx.Done()
		// The backend reached the process launch just as shutdown arrived.
		go func() {
			<-run.killed
			close(run.done)
		}()
		return run, nil
	}}
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": backend}, nil, nil)
	var end pipeline.PlanningEnd
	d.startPlanning(t.Context(), r, func(ctx context.Context) {
		_, end, _ = d.planningTurns(ctx, "claude:sonnet", agent.Spec{}, nil)
	})
	<-starting
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := d.stopPlanning(ctx); err != nil {
		t.Fatal(err)
	}
	if end != pipeline.PlanningKilled || run.kills.Load() != 1 || d.planningCount(r) != 0 {
		t.Fatalf("end=%v, kills=%d, rounds=%d; want stopped and cleaned up", end, run.kills.Load(), d.planningCount(r))
	}
}
