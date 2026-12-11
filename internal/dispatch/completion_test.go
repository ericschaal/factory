package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

type completionStore struct {
	beadStore
	bead *beads.Bead
}

func (s completionStore) Show(context.Context, string) (*beads.Bead, error)        { return s.bead, nil }
func (completionStore) Update(context.Context, string, string, beads.Update) error { return nil }
func (completionStore) Comment(context.Context, string, string, string) error      { return nil }

type completionRun struct {
	agent.Run
	result agentrun.Result
}

func (r completionRun) Wait() agentrun.Result { return r.result }
func (completionRun) Kill()                   {}

type completionJob struct {
	job
	calls    int
	applyErr error
}

func (j *completionJob) check(context.Context, *Dispatcher, *Repo, []byte) error { return nil }
func (j *completionJob) apply(context.Context, *Dispatcher, *liveRun, *beads.Bead, pipeline.State) error {
	j.calls++
	err := j.applyErr
	j.applyErr = nil
	return err
}
func (j *completionJob) cleanup(*Dispatcher, *Repo) {}

func TestApplyRetryOutlivesAgentTimeout(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const run = "factory-test"
	b := &beads.Bead{ID: "test-1", Status: beads.StatusInProgress, Assignee: run, Labels: []string{beads.StageImplement, pipeline.Refined}}
	r := NewRepo(t.TempDir(), nil)
	r.BD = completionStore{bead: b}
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	d.SetNow(func() time.Time { return now })
	d.Timeout, d.Interval = 2*time.Second, time.Second
	d.lastTick = now
	j := &completionJob{applyErr: errors.New("temporary apply failure")}
	var recorded string
	r.onRecord = func(_ string, doc runrec.Doc) { recorded = doc.Mode }
	lr := &liveRun{id: run, repo: r, bead: b, job: j, run: completionRun{}, started: now, active: time.Second}
	d.finish(t.Context(), lr, pipeline.Exit{Result: agentrun.Result{Structured: []byte("{}")}})
	if j.calls != 1 {
		t.Fatalf("first apply calls = %d, want 1", j.calls)
	}
	now = now.Add(2 * time.Second)
	d.superviseRuns(t.Context())
	if j.calls != 2 || lr.timedOut {
		t.Errorf("successful agent was timed out while apply was pending: apply calls=%d, timedOut=%v, recorded=%q", j.calls, lr.timedOut, recorded)
	}
}

func TestShutdownAppliesCompletedResultBeforeNotification(t *testing.T) {
	const run = "factory-shutdown"
	for _, killed := range []bool{false, true} {
		name := "completed"
		if killed {
			name = "killed"
		}
		t.Run(name, func(t *testing.T) {
			b := &beads.Bead{ID: "test-1", Status: beads.StatusInProgress, Assignee: run, Labels: []string{beads.StageImplement, pipeline.Refined}}
			r := NewRepo(t.TempDir(), nil)
			r.BD = completionStore{bead: b}
			d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
			j := &completionJob{}
			r.onRecord = func(_ string, doc runrec.Doc) {
				if !killed || doc.Mode != runrec.ModeInterrupted {
					t.Errorf("unexpected shutdown record: %+v", doc)
				}
			}
			// The process has ended, but the watcher has not forwarded its result yet.
			d.runs[run] = &liveRun{id: run, repo: r, bead: b, done: make(chan agentrun.Result, 1), run: completionRun{result: agentrun.Result{Structured: []byte("{}"), Killed: killed}}, job: j,
				started: time.Now(), start: pipeline.Start{Skill: runrec.SkillImplement}}
			d.Shutdown()
			want := 1
			if killed {
				want = 0
			}
			if j.calls != want {
				t.Errorf("apply called %d times, want %d", j.calls, want)
			}
		})
	}
}

func TestJobCleanupPreservesRunnerOwnershipRecord(t *testing.T) {
	r := NewRepo(t.TempDir(), nil)
	l := &liveRun{id: "factory-cleanup", repo: r}
	path := pidPath(r, l.id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("123\ndocker\nfactory-audit-run-agent-mock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	new(Dispatcher).cleanupRun(l)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("job cleanup deleted the runner's ownership record: %v", err)
	}
}

func TestRecoveryKeepsClaimWhenCleanupIsUncertain(t *testing.T) {
	const run = "factory-recovery"
	r := NewRepo(t.TempDir(), nil)
	if err := os.MkdirAll(pidPath(r, run), 0o700); err != nil {
		t.Fatal(err)
	}
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	b := beads.Bead{ID: "test-1", Status: beads.StatusInProgress, Assignee: run, Labels: []string{beads.StageImplement}}
	if d.recover(t.Context(), r, []beads.Bead{b}) {
		t.Error("recovery advanced despite an unreadable PID record")
	}
}
