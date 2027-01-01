package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestLoadJob(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body         string
		directory, wantErr bool
		skill, model       string
	}{
		{name: "missing"},
		{name: "unreadable", directory: true, wantErr: true},
		{name: "invalid JSON", body: `{`, wantErr: true},
		{name: "no job", body: `{"model":"other:x"}`, wantErr: true},
		{name: "implement", body: `{"model":"other:x","implement":{"input":{"worktree":"tree"}}}`, skill: runrec.SkillImplement, model: "other:x"},
		{name: "review", body: `{"model":"other:y","review":{"input":{"worktree":"tree"}}}`, skill: runrec.SkillReview, model: "other:y"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRepo(t.TempDir(), nil)
			path := jobPath(r, "run")
			if tc.directory {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if tc.body != "" {
				writeFile(t, path, tc.body)
			}
			j, model, err := loadJob(r, "run")
			if (err != nil) != tc.wantErr || model != tc.model {
				t.Errorf("model %q, error %v, want model %q, wantErr %v", model, err, tc.model, tc.wantErr)
			}
			if tc.skill == "" {
				if j != nil {
					t.Errorf("unexpected job: %+v", j)
				}
			} else if j == nil || j.skill() != tc.skill || j.workdir() != "tree" {
				t.Errorf("got %+v, want %s job in tree", j, tc.skill)
			}
		})
	}
}

func TestActionUpdate(t *testing.T) {
	cases := []struct {
		name string
		act  pipeline.Action
		want beads.Update
	}{
		{
			name: "move",
			act:  pipeline.Move{From: beads.StageImplement, To: beads.StageCI},
			want: beads.Update{Status: "open", Remove: []string{beads.StageImplement}, Add: []string{beads.StageCI}},
		},
		{
			name: "escalate",
			act:  pipeline.Escalate{},
			want: beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}},
		},
		{
			name: "hand up",
			act:  pipeline.HandUp{Stage: beads.StageImplement},
			want: beads.Update{Status: "open", Add: []string{beads.TierAdvanced}},
		},
		{
			name: "reshape",
			act:  pipeline.Reshape{Stage: beads.StageImplement, Reason: "spec is stale"},
			want: beads.Update{Status: "open", Remove: append([]string{beads.StageImplement, pipeline.Refined}, beadtype.Settled()...)},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The bead as an implement run claimed it.
			b := &beads.Bead{Status: beads.StatusInProgress, Assignee: "run-1", Labels: []string{beads.StageImplement, pipeline.Refined}}
			got, _, err := actionUpdate(b, pipeline.State{}, c.act)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("actionUpdate(%T) = %+v, want %+v", c.act, got, c.want)
			}
		})
	}
}

func TestWriteRunFiles(t *testing.T) {
	r := &Repo{Name: "demo", Path: t.TempDir()}
	want := map[string]string{
		"brief.md": "# Brief\nhello\n",
		"job.json": `{"skill":"implement-bead"}`,
	}
	if err := writeRunFiles(r, "run-1", want); err != nil {
		t.Fatalf("writeRunFiles: %v", err)
	}
	for name, body := range want {
		got, err := os.ReadFile(filepath.Join(runDir(r, "run-1"), name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if string(got) != body {
			t.Errorf("%s = %q, want %q", name, got, body)
		}
	}
}

type finishStubJob struct {
	job
	skillName string
	checkErr  error
	applyErr  error
	applies   int
	cleaned   bool
}

func (j *finishStubJob) skill() string          { return j.skillName }
func (j *finishStubJob) workdir() string        { return "" }
func (j *finishStubJob) schema() string         { return "" }
func (j *finishStubJob) workspace(*Repo) string { return "ws" }
func (j *finishStubJob) inputs() []string       { return nil }
func (j *finishStubJob) check(context.Context, *Dispatcher, *Repo, []byte) error {
	return j.checkErr
}
func (j *finishStubJob) apply(context.Context, *Dispatcher, *liveRun, *beads.Bead, pipeline.State) error {
	j.applies++
	return j.applyErr
}
func (j *finishStubJob) cleanup(*Dispatcher, *Repo) { j.cleaned = true }

type stubRepairBackend struct {
	agent.Backend
	gotSpec agent.Spec
	err     error
}

func (b *stubRepairBackend) Start(_ context.Context, spec agent.Spec) (agent.Run, error) {
	b.gotSpec = spec
	if b.err != nil {
		return nil, b.err
	}
	return completionRun{}, nil
}

func TestFinishJob(t *testing.T) {
	t.Parallel()

	newSetup := func(t *testing.T, j *finishStubJob, stopping bool, backend agent.Backend) (*Dispatcher, *Repo, *liveRun, *beads.Bead, *runrec.Doc) {
		t.Helper()
		b := &beads.Bead{
			ID:       "b-1",
			Status:   beads.StatusInProgress,
			Assignee: "run-1",
			Labels:   []string{beads.StageImplement, pipeline.Refined},
		}
		r := NewRepo(t.TempDir(), nil)
		r.BD = completionStore{bead: b}
		var record runrec.Doc
		r.onRecord = func(_ string, doc runrec.Doc) { record = doc }
		var backends map[string]agent.Backend
		if backend != nil {
			backends = map[string]agent.Backend{"fake": backend}
		}
		d := New(&config.Global{}, []*Repo{r}, backends, nil, nil)
		d.Workspace = newFakeWorkspace(t.TempDir())
		d.stopping = stopping
		lr := &liveRun{
			id:      b.Assignee,
			repo:    r,
			bead:    b,
			job:     j,
			run:     completionRun{},
			session: "sess-1",
			start:   pipeline.Start{Skill: j.skillName, Model: "fake:model"},
		}
		return d, r, lr, b, &record
	}

	t.Run("retryable read failure during shutdown retries next tick", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"review tree", reviewTreeErr{errors.New("git status failed")}},
			{"retryable harvest", harvestErr{fmt.Errorf("harvest: %w", pipeline.ErrInfra)}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				j := &finishStubJob{skillName: runrec.SkillImplement, checkErr: tc.err}
				d, _, lr, b, record := newSetup(t, j, true, nil)
				d.finishJob(t.Context(), lr, b, pipeline.State{}, pipeline.Exit{Result: agentrun.Result{Structured: []byte("{}")}})
				if lr.pending == nil || d.runs[lr.id] != lr {
					t.Errorf("run was not requeued for next tick: pending=%v, in runs=%v", lr.pending, d.runs[lr.id] == lr)
				}
				if j.applies != 0 || j.cleaned || record.Mode != "" {
					t.Errorf("applies=%d cleaned=%v record=%+v, want none", j.applies, j.cleaned, *record)
				}
			})
		}
	})

	t.Run("non-retryable harvest error during shutdown is treated as lost", func(t *testing.T) {
		t.Parallel()
		j := &finishStubJob{skillName: runrec.SkillImplement, checkErr: harvestErr{errors.New("branch missing")}}
		d, _, lr, b, record := newSetup(t, j, true, nil)
		d.finishJob(t.Context(), lr, b, pipeline.State{}, pipeline.Exit{Result: agentrun.Result{Structured: []byte("{}")}})
		if record.Mode != runrec.ModeInterrupted {
			t.Errorf("record mode = %q, want %q", record.Mode, runrec.ModeInterrupted)
		}
		if !j.cleaned || d.runs[lr.id] != nil {
			t.Errorf("cleaned=%v in runs=%v, want cleaned and removed", j.cleaned, d.runs[lr.id] != nil)
		}
	})

	t.Run("repair resumes session and logs retry event", func(t *testing.T) {
		t.Parallel()
		be := &stubRepairBackend{}
		j := &finishStubJob{skillName: runrec.SkillImplement, checkErr: errors.New("wrong head")}
		d, r, lr, b, record := newSetup(t, j, false, be)
		d.finishJob(t.Context(), lr, b, pipeline.State{}, pipeline.Exit{Result: agentrun.Result{Structured: []byte("{}")}})
		if lr.repairs != 1 {
			t.Errorf("repairs = %d, want 1", lr.repairs)
		}
		if d.runs[lr.id] != lr {
			t.Errorf("run not registered after repair start")
		}
		if !strings.Contains(be.gotSpec.Prompt, "wrong head") || !be.gotSpec.Resume || be.gotSpec.SessionID != "sess-1" {
			t.Errorf("repair spec = %+v, want resumed session with prompt", be.gotSpec)
		}
		if record.Mode != "" || j.cleaned {
			t.Errorf("unexpected completion record=%+v cleaned=%v", *record, j.cleaned)
		}
		if !r.Log.Seen(b.ID, events.RunRetried, "result rejected, repair turn 1") {
			t.Errorf("expected %s event", events.RunRetried)
		}
	})

	t.Run("repair start error falls through to failure handling", func(t *testing.T) {
		t.Parallel()
		be := &stubRepairBackend{err: errors.New("backend unavailable")}
		j := &finishStubJob{skillName: runrec.SkillImplement, checkErr: errors.New("wrong head")}
		d, r, lr, b, record := newSetup(t, j, false, be)
		d.finishJob(t.Context(), lr, b, pipeline.State{}, pipeline.Exit{Result: agentrun.Result{Structured: []byte("{}")}})
		if lr.repairs != 1 {
			t.Errorf("repairs = %d, want 1", lr.repairs)
		}
		if record.Mode != runrec.ModeCrash {
			t.Errorf("record mode = %q, want %q", record.Mode, runrec.ModeCrash)
		}
		if r.Log.Seen(b.ID, events.RunRetried, "result rejected, repair turn 1") {
			t.Error("recorded a repair turn that never started")
		}
		if !r.Log.Seen(b.ID, events.RunRetried, "crash, failure 1 → retry") {
			t.Error("missing fresh-run retry")
		}
		want := "the implement-bead result was rejected: wrong head. Could not start repair: backend unavailable"
		if !strings.Contains(record.Handoff, want) {
			t.Errorf("handoff = %q, want substring %q", record.Handoff, want)
		}
		if !j.cleaned || d.runs[lr.id] != nil {
			t.Errorf("cleaned=%v in runs=%v, want cleaned and removed", j.cleaned, d.runs[lr.id] != nil)
		}
	})

	t.Run("apply failRun records failure and cleans up", func(t *testing.T) {
		t.Parallel()
		j := &finishStubJob{skillName: runrec.SkillImplement, applyErr: failRun{why: "commit rejected"}}
		d, _, lr, b, record := newSetup(t, j, false, nil)
		d.finishJob(t.Context(), lr, b, pipeline.State{}, pipeline.Exit{Result: agentrun.Result{Structured: []byte("{}")}})
		if j.applies != 1 || !j.cleaned {
			t.Errorf("applies=%d cleaned=%v, want 1 and true", j.applies, j.cleaned)
		}
		if record.Mode != runrec.ModeCrash || !strings.Contains(record.Handoff, "commit rejected") {
			t.Errorf("record = %+v, want crash with commit rejected", *record)
		}
	})
}
