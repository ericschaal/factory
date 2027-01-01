package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

type completionStore struct {
	beadStore
	bead      *beads.Bead
	updateErr error
}

func (s completionStore) Show(context.Context, string) (*beads.Bead, error) { return s.bead, nil }
func (s completionStore) Update(context.Context, string, string, beads.Update) error {
	return s.updateErr
}
func (completionStore) Comment(context.Context, string, string, string) error { return nil }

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

func TestClaimLostBeforeEscalation(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"before read", "crash", "infrastructure", "implement"} {
		t.Run(step, func(t *testing.T) {
			b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: "factory-lost",
				Labels: []string{beads.StageImplement, pipeline.Refined}}
			r := NewRepo(t.TempDir(), nil)
			r.BD = completionStore{bead: b, updateErr: beads.ErrGuard}
			n := &fakeNotifier{}
			d := New(&config.Global{}, []*Repo{r}, nil, n, nil)
			lr := &liveRun{id: b.Assignee, repo: r, bead: b, start: pipeline.Start{Skill: runrec.SkillImplement}}
			ctx := t.Context()
			switch step {
			case "before read":
				b.Assignee, b.Status = "", beads.StatusBlocked
				b.Labels = append(b.Labels, beads.NeedsHuman)
				d.finish(ctx, lr, pipeline.Exit{})
			case "crash":
				d.finishFailed(ctx, lr, pipeline.State{Failures: 1}, pipeline.Exit{}, "stopped")
			case "infrastructure":
				d.finishInterrupted(ctx, lr, pipeline.State{Infra: pipeline.MaxInfra - 1}, nil, true)
			case "implement":
				j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew}, out: contract.Implement{
					Outcome: contract.Outcome{Kind: contract.OutcomeEscalate, Question: &contract.Question{Proposal: "Try again."}},
				}}
				if err := j.apply(ctx, d, lr, b, pipeline.State{}); err != nil {
					t.Fatal(err)
				}
			}
			if len(n.sent) != 0 || r.Log.SeenEvent(b.ID, events.Escalated) || r.Log.SeenEvent(b.ID, events.RunCrashed) {
				t.Errorf("stale run asked the lead: %s", n.texts())
			}
			if !r.Log.SeenEvent(b.ID, events.RunEnded) {
				t.Error("lost the run's completion event")
			}
		})
	}
}

func TestNoRepairWithoutASkillSession(t *testing.T) {
	t.Parallel()
	b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: "factory-test", Labels: []string{beads.StageReview}}
	r := NewRepo(t.TempDir(), nil)
	r.BD = completionStore{bead: b}
	var record runrec.Doc
	r.onRecord = func(_ string, doc runrec.Doc) { record = doc }
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	lr := &liveRun{id: b.Assignee, repo: r, bead: b, job: &completionJob{job: &reviewJob{}}}
	cause := errors.New("review stopped before the skill ran")
	d.finish(t.Context(), lr, pipeline.Exit{Result: agentrun.Result{Err: cause, ExitCode: 1}})
	if lr.repairs != 0 || record.Mode != runrec.ModeCrash || !strings.Contains(record.Handoff, cause.Error()) {
		t.Errorf("repairs=%d, mode=%q, handoff=%q", lr.repairs, record.Mode, record.Handoff)
	}
}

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

func TestInterruptedRunSessionAndLimitPause(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		name        string
		skill       string
		stage       string
		exit        pipeline.Exit
		wantSession string
		wantPaused  bool
	}{
		{
			name:        "non-implement interruption clears saved session",
			skill:       runrec.SkillReview,
			stage:       beads.StageReview,
			exit:        pipeline.Exit{Lost: true, Result: agentrun.Result{SessionID: "s-review"}},
			wantSession: "",
		},
		{
			name:        "implement interruption keeps saved session",
			skill:       runrec.SkillImplement,
			stage:       beads.StageImplement,
			exit:        pipeline.Exit{Lost: true, Result: agentrun.Result{SessionID: "s-impl"}},
			wantSession: "s-impl",
		},
		{
			name:  "usage limit pauses affected model even when infra flag is set",
			skill: runrec.SkillReview,
			stage: beads.StageReview,
			exit: pipeline.Exit{
				Infra: true,
				Result: agentrun.Result{
					SessionID: "s-limit",
					Err:       &agentrun.LimitError{Line: "Claude usage limit reached", Reset: reset},
				},
			},
			wantSession: "",
			wantPaused:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: "factory-test", Labels: []string{tc.stage}}
			r := NewRepo(t.TempDir(), nil)
			r.BD = completionStore{bead: b}
			var record runrec.Doc
			r.onRecord = func(_ string, doc runrec.Doc) { record = doc }
			d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			d.SetNow(func() time.Time { return now })
			lr := &liveRun{
				id:      b.Assignee,
				repo:    r,
				bead:    b,
				started: now,
				start:   pipeline.Start{Skill: tc.skill, Model: "claude:claude-sonnet-5-5"},
			}
			d.finish(t.Context(), lr, tc.exit)
			if record.Mode != runrec.ModeInterrupted {
				t.Fatalf("record mode = %q, want %q", record.Mode, runrec.ModeInterrupted)
			}
			if record.Session != tc.wantSession {
				t.Errorf("record session = %q, want %q", record.Session, tc.wantSession)
			}
			if record.Infra {
				t.Errorf("record infra = true, want false")
			}
			c, err := d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			paused := !c.Limits["claude"].Until.IsZero()
			if paused != tc.wantPaused {
				t.Errorf("claude paused = %v (limits %v), want %v", paused, c.Limits, tc.wantPaused)
			}
			if tc.wantPaused && !c.Limits["claude"].Until.Equal(reset) {
				t.Errorf("claude pause until = %v, want %v", c.Limits["claude"].Until, reset)
			}
		})
	}
}

type launchStore struct {
	completionStore
	updates *[]beads.Update
}

func (s launchStore) Update(_ context.Context, _, _ string, u beads.Update) error {
	*s.updates = append(*s.updates, u)
	return s.updateErr
}

func TestLaunchFailed(t *testing.T) {
	t.Parallel()
	infra := fmt.Errorf("clone step: %w", pipeline.ErrInfra)
	network := fmt.Errorf("git fetch: %w", pipeline.ErrNetwork)
	stopped := &pipeline.Stopped{Model: "other:stopped", Session: "s-stopped"}
	for _, tc := range []struct {
		name        string
		err         error
		updateErr   error
		stopped     *pipeline.Stopped
		wantRelease bool // the claim's release was attempted
		wantCleaned bool
		wantRecord  runrec.Doc // Mode, Model, Session and Infra
		wantEvent   string
		wantDetail  string
	}{
		{name: "cleanup failure leaves the claim and workspace", err: errors.Join(infra, agentrun.ErrCleanup), stopped: stopped},
		{
			name: "ordinary failure", err: errors.New("setup failed"), stopped: stopped,
			wantRelease: true, wantCleaned: true,
			wantRecord: runrec.Doc{Mode: runrec.ModeCrash, Model: "fake:model"},
			wantEvent:  events.RunRetried, wantDetail: "crash, failure 1 → retry",
		},
		{
			name: "docker down", err: infra,
			wantRelease: true, wantCleaned: true,
			wantRecord: runrec.Doc{Mode: runrec.ModeInterrupted, Model: "fake:model", Infra: true},
			wantEvent:  events.RunEnded, wantDetail: "interrupted: docker could not ready the run",
		},
		{
			name: "docker down after a stopped run", err: infra, stopped: stopped,
			wantRelease: true, wantCleaned: true,
			wantRecord: runrec.Doc{Mode: runrec.ModeInterrupted, Model: "other:stopped", Session: "s-stopped", Infra: true},
			wantEvent:  events.RunEnded, wantDetail: "interrupted: docker could not ready the run",
		},
		{
			name: "network error", err: network, stopped: stopped,
			wantRelease: true, wantCleaned: true,
			wantEvent: events.RunEnded, wantDetail: "not started: git fetch",
		},
		{
			name: "cancellation", err: context.Canceled,
			wantRelease: true, wantCleaned: true,
			wantEvent: events.RunEnded, wantDetail: "not started: context canceled",
		},
		{
			name: "network error on a claim already lost", err: network, updateErr: beads.ErrGuard,
			wantRelease: true, wantCleaned: true,
			wantEvent: events.RunEnded, wantDetail: "not started: git fetch",
		},
		{
			name: "network error on a claim that could not be freed", err: network, updateErr: errors.New("bd is down"),
			wantRelease: true, wantCleaned: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: "factory-test", Labels: []string{beads.StageImplement}}
			r := NewRepo(t.TempDir(), nil)
			var updates []beads.Update
			r.BD = launchStore{completionStore{bead: b, updateErr: tc.updateErr}, &updates}
			var record runrec.Doc
			r.onRecord = func(_ string, doc runrec.Doc) { record = doc }
			d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
			j := &finishStubJob{}
			lr := &liveRun{id: b.Assignee, repo: r, bead: b, job: j, start: pipeline.Start{Skill: runrec.SkillImplement, Model: "fake:model"}}

			d.launchFailed(t.Context(), lr, pipeline.State{Stopped: tc.stopped}, "could not start", tc.err)

			if (len(updates) == 1) != tc.wantRelease || len(updates) > 1 {
				t.Fatalf("%d updates %+v, want release %v", len(updates), updates, tc.wantRelease)
			}
			for _, u := range updates {
				if u.Status != beads.StatusOpen || u.Assignee == nil || *u.Assignee != "" || u.IfAssignee == nil || *u.IfAssignee != lr.id {
					t.Errorf("update %+v, want the claim freed while %s holds it", u, lr.id)
				}
			}
			if j.cleaned != tc.wantCleaned {
				t.Errorf("cleaned = %v, want %v", j.cleaned, tc.wantCleaned)
			}
			got := runrec.Doc{Mode: record.Mode, Model: record.Model, Session: record.Session, Infra: record.Infra}
			if !reflect.DeepEqual(got, tc.wantRecord) {
				t.Errorf("record = %+v, want %+v", got, tc.wantRecord)
			}
			evs, err := r.Log.Read()
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantEvent == "" {
				if len(evs) != 0 {
					t.Errorf("events = %+v, want none", evs)
				}
				return
			}
			if len(evs) != 1 || evs[0].Event != tc.wantEvent || !strings.HasPrefix(evs[0].Detail, tc.wantDetail) {
				t.Errorf("events = %+v, want one %s starting %q", evs, tc.wantEvent, tc.wantDetail)
			}
		})
	}
}

func TestRunEventFailureStillSettlesRun(t *testing.T) {
	t.Parallel()
	r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
	if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: "factory-test", Labels: []string{beads.StageReview}}
	r.BD = completionStore{bead: b}
	var record runrec.Doc
	r.onRecord = func(_ string, doc runrec.Doc) { record = doc }
	var out strings.Builder
	d := &Dispatcher{Out: &out}
	lr := &liveRun{id: b.Assignee, repo: r, bead: b}
	d.finishFailed(t.Context(), lr, pipeline.State{}, pipeline.Exit{}, "stopped")
	if record.Run != lr.id || record.Mode != runrec.ModeCrash {
		t.Errorf("missing crash record for %s: %+v", lr.id, record)
	}
	for _, want := range []string{"demo b-1", lr.id, events.RunRetried, events.Path(r.Path), syscall.EISDIR.Error()} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("diagnostic %q missing %q", out.String(), want)
		}
	}
}

func TestReviewCompletionEvents(t *testing.T) {
	t.Parallel()
	r := NewRepo(t.TempDir(), nil)
	var out strings.Builder
	d := &Dispatcher{Out: &out}
	lr := &liveRun{id: "factory-review", repo: r, bead: &beads.Bead{ID: "b-1"},
		started: d.Now(), usage: agentrun.Usage{Input: 42}}
	w := runrec.Write{Outcome: "merge", PR: "https://example.com/pull/1"}
	d.ended(t.Context(), lr, w, "approved")
	if out.Len() != 0 {
		t.Errorf("unexpected diagnostic: %s", out.String())
	}
	evs, err := r.Log.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Event != events.RunEnded || evs[1].Event != events.ReviewVerdict {
		t.Fatalf("want run end then verdict, got %+v", evs)
	}
	for _, ev := range evs {
		if ev.Run != lr.id || ev.Bead != lr.bead.ID || ev.Link != w.PR {
			t.Errorf("wrong review identity: %+v", ev)
		}
	}
	if evs[0].Usage == nil || *evs[0].Usage != lr.usage || evs[1].Usage != nil || evs[1].Detail != "approved" {
		t.Errorf("wrong review payloads: %+v", evs)
	}
}

type cleanupSpyJob struct {
	job
	cleaned bool
}

func (j *cleanupSpyJob) cleanup(*Dispatcher, *Repo) { j.cleaned = true }

func TestClaimLostEventFailureKeepsResult(t *testing.T) {
	t.Parallel()
	const runID = "factory-lost"

	t.Run("releaseTo", func(t *testing.T) {
		t.Parallel()
		r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
		if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: runID, Labels: []string{beads.StageImplement, pipeline.Refined}}
		r.BD = completionStore{bead: b, updateErr: beads.ErrGuard}
		var out strings.Builder
		d := &Dispatcher{Out: &out}
		lr := &liveRun{id: runID, repo: r, bead: b, start: pipeline.Start{Skill: runrec.SkillImplement}}
		released, err := d.releaseTo(t.Context(), lr, pipeline.State{}, beads.Update{Status: beads.StatusOpen}, &runrec.Write{Run: runID})
		if released || err != nil {
			t.Fatalf("releaseTo = (%v, %v), want (false, nil)", released, err)
		}
		for _, want := range []string{"demo b-1: run " + runID + ": record " + events.RunEnded + ":", events.Path(r.Path), syscall.EISDIR.Error()} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("diagnostic %q missing %q", out.String(), want)
			}
		}
	})

	t.Run("closeAfterImplement", func(t *testing.T) {
		t.Parallel()
		r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
		if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: runID, Labels: []string{beads.StageImplement, pipeline.Refined}}
		r.BD = completionStore{bead: b, updateErr: beads.ErrGuard}
		var out strings.Builder
		d := &Dispatcher{Out: &out}
		lr := &liveRun{id: runID, repo: r, bead: b, start: pipeline.Start{Skill: runrec.SkillImplement}}
		if err := d.closeAfterImplement(t.Context(), lr, pipeline.State{}, pipeline.Close{Reason: "already done"}, runrec.Write{Run: runID}); err != nil {
			t.Fatalf("closeAfterImplement = %v, want nil", err)
		}
		for _, want := range []string{"demo b-1: run " + runID + ": record " + events.RunEnded + ":", events.Path(r.Path), syscall.EISDIR.Error()} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("diagnostic %q missing %q", out.String(), want)
			}
		}
	})

	t.Run("finish", func(t *testing.T) {
		t.Parallel()
		r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
		if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		b := &beads.Bead{ID: "b-1", Status: beads.StatusBlocked, Assignee: "", Labels: []string{beads.StageImplement, beads.NeedsHuman}}
		r.BD = completionStore{bead: b}
		n := &fakeNotifier{}
		var out strings.Builder
		d := New(&config.Global{}, []*Repo{r}, nil, n, &out)
		spy := &cleanupSpyJob{}
		lr := &liveRun{id: runID, repo: r, bead: b, job: spy, start: pipeline.Start{Skill: runrec.SkillImplement}}
		d.finish(t.Context(), lr, pipeline.Exit{})
		if !spy.cleaned {
			t.Error("finish did not clean up the lost-claim run")
		}
		if len(n.sent) != 0 {
			t.Errorf("stale run sent notifications: %s", n.texts())
		}
		for _, want := range []string{"demo b-1: run " + runID + ": record " + events.RunEnded + ":", events.Path(r.Path), syscall.EISDIR.Error()} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("diagnostic %q missing %q", out.String(), want)
			}
		}
	})
}
