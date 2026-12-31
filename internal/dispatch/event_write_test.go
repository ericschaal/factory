package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
)

type memBeadStore struct {
	beadStore
	mu    sync.Mutex
	next  int
	beads map[string]*beads.Bead
}

func newMemBeadStore(initial ...beads.Bead) *memBeadStore {
	s := &memBeadStore{beads: map[string]*beads.Bead{}}
	for _, b := range initial {
		cp := b
		cp.Labels = slices.Clone(b.Labels)
		s.beads[b.ID] = &cp
	}
	s.next = len(initial)
	return s
}

func (s *memBeadStore) clone(b *beads.Bead) *beads.Bead {
	cp := *b
	cp.Labels = slices.Clone(b.Labels)
	if b.Metadata != nil {
		cp.Metadata = make(map[string]json.RawMessage, len(b.Metadata))
		for k, v := range b.Metadata {
			cp.Metadata[k] = slices.Clone(v)
		}
	}
	return &cp
}

func (s *memBeadStore) List(_ context.Context, status, label string) ([]beads.Bead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	statuses := strings.Split(status, ",")
	var out []beads.Bead
	for _, b := range s.beads {
		if status != "" && status != beads.StatusAll && !slices.Contains(statuses, b.Status) {
			continue
		}
		if label != "" && !b.Has(label) {
			continue
		}
		out = append(out, *s.clone(b))
	}
	return out, nil
}

func (s *memBeadStore) Show(_ context.Context, id string) (*beads.Bead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.beads[id]
	if !ok {
		return nil, beads.ErrNotFound
	}
	return s.clone(b), nil
}

func (s *memBeadStore) Update(_ context.Context, id, _ string, u beads.Update) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.beads[id]
	if !ok {
		return beads.ErrNotFound
	}
	if u.IfStatus != "" && b.Status != u.IfStatus {
		return beads.ErrGuard
	}
	if u.IfAssignee != nil && b.Assignee != *u.IfAssignee {
		return beads.ErrGuard
	}
	if u.IfRevision != "" && b.Revision != u.IfRevision {
		return beads.ErrGuard
	}
	if u.Status != "" {
		b.Status = u.Status
	}
	if u.Assignee != nil {
		b.Assignee = *u.Assignee
	}
	for _, l := range u.Remove {
		b.Labels = slices.DeleteFunc(b.Labels, func(x string) bool { return x == l })
	}
	for _, l := range u.Add {
		if !slices.Contains(b.Labels, l) {
			b.Labels = append(b.Labels, l)
		}
	}
	if u.Text != nil {
		if u.Text.Title != "" {
			b.Title = u.Text.Title
		}
		if u.Text.Description != "" {
			b.Description = u.Text.Description
		}
		if u.Text.Acceptance != "" {
			b.AcceptanceCriteria = u.Text.Acceptance
		}
		if u.Text.Design != "" {
			b.Design = u.Text.Design
		}
		if u.Text.Priority != 0 {
			b.Priority = u.Text.Priority
		}
	}
	if u.State != nil {
		raw, err := json.Marshal(u.State)
		if err != nil {
			return err
		}
		if b.Metadata == nil {
			b.Metadata = map[string]json.RawMessage{}
		}
		b.Metadata[beads.MetaKey] = raw
	}
	return nil
}

func (s *memBeadStore) File(_ context.Context, _ string, spec beads.Spec) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	id := fmt.Sprintf("demo-%d", s.next)
	b := &beads.Bead{
		ID:                 id,
		Title:              spec.Title,
		Type:               spec.Type,
		Description:        spec.Description,
		Design:             spec.Design,
		AcceptanceCriteria: spec.Acceptance,
		Priority:           spec.Priority,
		Status:             spec.Status,
		Labels:             slices.Clone(spec.Labels),
		Metadata:           spec.Metadata,
	}
	s.beads[id] = b
	return id, nil
}

func (*memBeadStore) Comment(context.Context, string, string, string) error { return nil }
func (*memBeadStore) KVGet(context.Context, string) (string, bool, error)   { return "", false, nil }
func (*memBeadStore) Lint(context.Context, string) string                   { return "" }

func TestReplanEventWriteFailures(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	repoDir := filepath.Join(tmp, "demo")
	mirror := filepath.Join(tmp, "mirror.git")

	run(t, tmp, "git", "init", "-q", "--bare", "-b", "main", remote)
	run(t, tmp, "git", "init", "-q", "--bare", "-b", "unused", mirror)
	run(t, tmp, "git", "clone", "-q", remote, repoDir)
	run(t, repoDir, "git", "config", "user.name", "Test")
	run(t, repoDir, "git", "config", "user.email", "t@example.com")
	writeFile(t, filepath.Join(repoDir, "a.txt"), "one\n")
	run(t, repoDir, "git", "add", "a.txt")
	run(t, repoDir, "git", "commit", "-qm", "init")
	run(t, repoDir, "git", "push", "-q", "origin", "main")

	store := newMemBeadStore(beads.Bead{
		ID:          "demo-1",
		Title:       "Export run history",
		Type:        "task",
		Status:      beads.StatusOpen,
		Labels:      []string{beads.Replan},
		Description: "Export run history as JSON.",
	})
	r := NewRepo(repoDir, &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:sonnet"}}})
	r.SetFacts(Facts{Branch: "main"})
	r.Mirror = mirror
	r.Git = &gitx.Repo{Dir: repoDir}
	r.BD = store
	if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var calls int
	be := planningStartFunc{start: func(_ context.Context, _ agent.Spec) (agent.Run, error) {
		calls++
		close(started)
		<-release
		ready := readyBead("x", "Export run history")
		ready.ID = "demo-1"
		raw, err := json.Marshal(contract.Plan{Beads: []contract.PlannedBead{ready}})
		if err != nil {
			t.Fatal(err)
		}
		return completionRun{result: agentrun.Result{Structured: raw, SessionID: "sess-1"}}, nil
	}}
	out := &lockedBuffer{}
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, out)
	d.Workspace = newFakeWorkspace(t.TempDir())

	d.maybeReplan(t.Context(), r, &config.Control{})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("replan did not start; logs:\n%s", out.String())
	}
	runs := d.planningRuns()
	if len(runs) != 1 {
		close(release)
		t.Fatalf("planning runs = %d, want 1", len(runs))
	}
	close(release)
	<-runs[0].done

	if calls != 1 {
		t.Fatalf("planner start calls = %d, want 1", calls)
	}
	gotBead, err := store.Show(t.Context(), "demo-1")
	if err != nil {
		t.Fatal(err)
	}
	if !gotBead.Has(beads.Ready) || gotBead.Has(beads.Replan) {
		t.Fatalf("bead after replan = %+v, want ready without replan label", gotBead.Labels)
	}

	logs := out.String()
	re := regexp.MustCompile(`demo demo-1: run (factory-replan-[^\s:]+): record replan\.started:`)
	m := re.FindStringSubmatch(logs)
	if m == nil {
		t.Fatalf("missing replan.started diagnostic in:\n%s", logs)
	}
	runID := m[1]
	for _, want := range []string{
		"demo demo-1: run " + runID + ": record " + events.ReplanStarted + ":",
		"demo demo-1: run " + runID + ": record " + events.ReplanEnded + ":",
		events.Path(r.Path),
		syscall.EISDIR.Error(),
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("diagnostic log missing %q:\n%s", want, logs)
		}
	}
}

func TestReplanUsageLimitEventWriteFailure(t *testing.T) {
	t.Parallel()
	r := NewRepo(filepath.Join(t.TempDir(), "demo"), &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:sonnet"}}})
	store := newMemBeadStore(beads.Bead{
		ID:          "demo-2",
		Title:       "Import run history",
		Type:        "task",
		Status:      beads.StatusOpen,
		Labels:      []string{beads.Replan},
		Description: "Import run history.",
	})
	r.BD = store
	if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	be := planningStartFunc{start: func(_ context.Context, _ agent.Spec) (agent.Run, error) {
		return completionRun{result: agentrun.Result{Err: &agentrun.LimitError{Reset: until, Model: "sonnet"}}}, nil
	}}
	var out strings.Builder
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, &out)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "control.json"))
	d.SetNow(func() time.Time { return now })
	d.Workspace = newFakeWorkspace(t.TempDir())

	const runID = "factory-replan-limit"
	d.replan(t.Context(), r, runID, "ws-limit", "demo-2", "claude:sonnet")

	ctrl, err := d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := ctrl.Limits["claude"].Until; !got.Equal(until) {
		t.Fatalf("claude limit until = %v, want %v", got, until)
	}
	gotBead, err := store.Show(t.Context(), "demo-2")
	if err != nil {
		t.Fatal(err)
	}
	if !gotBead.Has(beads.Replan) {
		t.Errorf("bead lost replan label on usage limit: %v", gotBead.Labels)
	}
	logs := out.String()
	for _, want := range []string{
		"demo demo-2: run " + runID + ": record " + events.ReplanEnded + ":",
		events.Path(r.Path),
		syscall.EISDIR.Error(),
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("diagnostic log missing %q:\n%s", want, logs)
		}
	}
}

func TestRefineApplyEventWriteFailures(t *testing.T) {
	t.Parallel()
	r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
	if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	moveBead := beads.Bead{
		ID:          "demo-1",
		Title:       "Cache lookup",
		Type:        "task",
		Status:      beads.StatusOpen,
		Description: "It is slow.",
	}
	rateBead := beads.Bead{
		ID:          "demo-2",
		Title:       "Fix crash",
		Type:        "bug",
		Status:      beads.StatusOpen,
		Description: "Crashes on startup.",
	}
	store := newMemBeadStore(moveBead, rateBead)
	r.BD = store
	var out strings.Builder
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)

	in := contract.RefineInput{
		Product: contract.Brief{Purpose: "Keep the service reliable."},
		Backlog: []contract.BacklogBead{
			{ID: moveBead.ID, Hash: pipeline.Hash(&moveBead)},
			{ID: rateBead.ID, Hash: pipeline.Hash(&rateBead)},
		},
	}
	refineOut := contract.Refine{
		Moves: []contract.Move{
			{
				ID:     moveBead.ID,
				Action: "ready",
				Reason: "Spec is complete.",
				Spec: &contract.Respec{
					Title:       "Cache lookup",
					Description: "Cache the expensive lookup.",
					Design:      "Keep a small map. Out of scope: eviction.",
					Criteria:    []string{"Repeated lookups hit the cache."},
					Size:        "s",
					Rating:      contract.Rating{Urgent: "no"},
				},
			},
			{
				ID:     rateBead.ID,
				Action: "rate",
				Reason: "Startup crash is urgent.",
				Rating: &contract.Rating{Urgent: "yes"},
			},
		},
		Ideas: []contract.Idea{
			{
				Title:       "Add metrics",
				Type:        "task",
				Description: "Track lookup hit rate.",
				Rating:      contract.Rating{Urgent: "no"},
			},
		},
		Notes: "Queue is in good shape.",
	}

	const runID = "factory-refine-1"
	now := func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) }
	notice, rw := d.applyRefine(t.Context(), r, now, runID, in, refineOut, "claude:sonnet", "sess-1")

	if rw.err != nil || rw.outdated || len(rw.writes) != 3 {
		t.Fatalf("roundWrites = %+v, want 3 applied writes with no error", rw)
	}
	if notice == nil || notice.Line != "1 made ready, 1 rated, 1 new ideas." {
		t.Fatalf("notice = %+v, want 1 made ready, 1 rated, 1 new ideas.", notice)
	}
	b1, err := store.Show(t.Context(), "demo-1")
	if err != nil || !b1.Has(beads.Ready) {
		t.Errorf("demo-1 after applyRefine = %+v, err = %v; want ready", b1, err)
	}
	b2, err := store.Show(t.Context(), "demo-2")
	if err != nil || !b2.Has(pipeline.UrgentYes) {
		t.Errorf("demo-2 after applyRefine = %+v, err = %v; want urgent", b2, err)
	}
	b3, err := store.Show(t.Context(), "demo-3")
	if err != nil || b3.Status != beads.StatusDeferred || b3.Title != "Add metrics" {
		t.Errorf("demo-3 after applyRefine = %+v, err = %v; want deferred idea", b3, err)
	}

	logs := out.String()
	for _, want := range []string{
		"demo demo-1: run " + runID + ": record " + events.RefineMove + ":",
		"demo demo-2: run " + runID + ": record " + events.RefineMove + ":",
		"demo demo-3: run " + runID + ": record " + events.RefineMove + ":",
		"demo: run " + runID + ": record " + events.RefineNotes + ":",
		events.Path(r.Path),
		syscall.EISDIR.Error(),
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("diagnostic log missing %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "demo :") {
		t.Errorf("diagnostic log contains empty bead placeholder:\n%s", logs)
	}
}

func TestObservationEventWriteFailures(t *testing.T) {
	t.Parallel()
	r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
	path := events.Path(r.Path)
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)
	b := beads.Bead{ID: "demo-1", Title: "Cache lookup", CreatedAt: r.Log.First.Add(time.Second), Labels: []string{"a", "b"}}
	pr := github.PR{Number: 23, State: github.PROpen, URL: "https://example.org/pull/23", HeadRefOid: "abc123"}
	observe := func() {
		d.noticeNewBeads(r, []beads.Bead{b})
		d.noticePR(r, &b, &pr)
	}
	observe()
	want := []events.Event{
		{Event: events.BeadFiled, Detail: "a b"},
		{Event: events.PROpened, Detail: "#23", Link: pr.URL},
		{Event: events.BranchPushed, Detail: pr.HeadRefOid, Link: pr.URL},
	}
	for _, ev := range want {
		msg := "demo demo-1: record " + ev.Event + ": open " + path + ": " + syscall.EISDIR.Error()
		if !strings.Contains(out.String(), msg) {
			t.Errorf("missing %q in %q", msg, out.String())
		}
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	observe()
	observe()
	if out.Len() != 0 {
		t.Errorf("retry and duplicate logged %q", out.String())
	}
	got, err := r.Log.Read()
	if err != nil || len(got) != len(want) {
		t.Fatalf("journal after retry and duplicate = %+v, %v", got, err)
	}
	for i, ev := range got {
		if ev.Bead != b.ID || ev.Title != b.Title || ev.Event != want[i].Event ||
			ev.Detail != want[i].Detail || ev.Link != want[i].Link {
			t.Errorf("event %d for %s = %+v, want %+v", i, b.ID, ev, want[i])
		}
	}
}

func TestQueueUncoverEventWriteFailure(t *testing.T) {
	t.Parallel()
	r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
	if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)
	covered := beadtype.CoveredLabel("design")
	b := beads.Bead{ID: "demo-1", Status: beads.StatusOpen, Labels: []string{
		beads.Ready, pipeline.Refined, beadtype.RiskLabel("design"), covered, pipeline.GoalPrefix + "old",
	}}
	r.BD = newMemBeadStore(b)
	state := pipeline.State{V: pipeline.StateVersion, Covered: []contract.Covered{
		{Risk: "design", Goal: "old", Quote: "previous goal"},
	}}
	if err := r.BD.Update(t.Context(), b.ID, actorDispatcher, beads.Update{State: state}); err != nil {
		t.Fatal(err)
	}
	if result, err := d.queueBead(t.Context(), r, b.ID, time.Now(), "queue"); err != nil || result != "" {
		t.Fatalf("queueBead = %q, %v", result, err)
	}
	cur, err := r.BD.Show(t.Context(), b.ID)
	if err != nil || cur.Has(covered) || cur.Stage() != "" {
		t.Fatalf("want uncovered bead in backlog, got %+v, %v", cur, err)
	}
	if !strings.Contains(out.String(), "demo demo-1: record "+events.BeadUncovered+":") {
		t.Errorf("missing uncover diagnostic in %q", out.String())
	}
}
