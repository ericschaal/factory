package dispatch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

func TestReportProblem(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Name: "app", Path: dir, Log: events.Open(dir, "app")}
	var last string
	logf := func(format string, a ...any) {
		t.Errorf("unexpected diagnostic: %s", fmt.Sprintf(format, a...))
	}
	for _, raw := range []string{
		`{"verdict":"merge"}`,                                   // no problem
		`{"verdict":"merge","problem":"  "}`,                    // blank
		`{"verdict":"merge","problem":"gh returned no checks"}`, // logged
		`{"verdict":"merge","problem":"gh returned no checks"}`, // a repair turn repeating it
		`not json`,
		`{"problem":"the test command is missing"}`, // a new one
	} {
		reportProblem(logf, r, events.Event{Bead: "app-1", Run: "run-1"}, []byte(raw), &last)
	}
	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range evs {
		if e.Event != events.RunProblem || e.Bead != "app-1" || e.Run != "run-1" {
			t.Errorf("event %+v, want run.problem on app-1's run-1", e)
		}
		got = append(got, e.Detail)
	}
	want := []string{"gh returned no checks", "the test command is missing"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("logged %q, want %q", got, want)
	}
}

func TestReportProblemWriteFailure(t *testing.T) {
	t.Parallel()

	t.Run("with bead and run preserves duplicate suppression", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "app")
		r := NewRepo(dir, nil)
		if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		var lines []string
		logf := func(format string, a ...any) {
			lines = append(lines, fmt.Sprintf(format, a...))
		}
		var last string
		for _, raw := range []string{
			`{"problem":"gh returned no checks"}`,
			`{"problem":"gh returned no checks"}`, // repeated on a repair turn
			`{"problem":"the test command is missing"}`,
		} {
			reportProblem(logf, r, events.Event{Bead: "app-1", Run: "run-1"}, []byte(raw), &last)
		}
		if len(lines) != 2 {
			t.Fatalf("diagnostics = %d (%q), want 2", len(lines), lines)
		}
		for i, line := range lines {
			for _, want := range []string{"app app-1: run run-1: record " + events.RunProblem + ":", events.Path(r.Path), syscall.EISDIR.Error()} {
				if !strings.Contains(line, want) {
					t.Errorf("diagnostic[%d] = %q, missing %q", i, line, want)
				}
			}
		}
	})

	t.Run("with run only omits empty bead", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "app")
		r := NewRepo(dir, nil)
		if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		logf := func(format string, a ...any) {
			fmt.Fprintf(&out, format+"\n", a...)
		}
		var last string
		reportProblem(logf, r, events.Event{Run: "refine-1"}, []byte(`{"problem":"missing tool"}`), &last)
		got := out.String()
		for _, want := range []string{"app: run refine-1: record " + events.RunProblem + ":", events.Path(r.Path), syscall.EISDIR.Error()} {
			if !strings.Contains(got, want) {
				t.Errorf("diagnostic %q missing %q", got, want)
			}
		}
		if strings.Contains(got, "app :") {
			t.Errorf("diagnostic %q contains empty bead placeholder", got)
		}
	})

	t.Run("finishJob reports problem write failure to dispatcher log", func(t *testing.T) {
		t.Parallel()
		r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
		if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		b := &beads.Bead{ID: "b-1", Status: beads.StatusInProgress, Assignee: "factory-job", Labels: []string{beads.StageReview}}
		r.BD = completionStore{bead: b}
		var out strings.Builder
		d := &Dispatcher{Out: &out}
		lr := &liveRun{id: b.Assignee, repo: r, bead: b, job: &completionJob{job: &reviewJob{}}}
		raw := []byte(`{"verdict":"merge","problem":"gh returned no checks"}`)
		d.finishJob(t.Context(), lr, b, pipeline.State{}, pipeline.Exit{Result: agentrun.Result{Structured: raw}})
		d.finishJob(t.Context(), lr, b, pipeline.State{}, pipeline.Exit{Result: agentrun.Result{Structured: raw}})
		got := out.String()
		wantPrefix := "demo b-1: run factory-job: record " + events.RunProblem + ":"
		if count := strings.Count(got, wantPrefix); count != 1 {
			t.Errorf("problem diagnostic count = %d, want 1 in:\n%s", count, got)
		}
		for _, want := range []string{wantPrefix, events.Path(r.Path), syscall.EISDIR.Error()} {
			if !strings.Contains(got, want) {
				t.Errorf("diagnostic %q missing %q", got, want)
			}
		}
	})

	t.Run("door File reports problem write failure without bead or run", func(t *testing.T) {
		t.Parallel()
		r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
		if err := os.MkdirAll(events.Path(r.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		store := &planRetryStore{}
		r.BD = store
		var out strings.Builder
		door := doorBacklog{Repo: r, out: &out}
		raw, err := json.Marshal(contract.Plan{
			Beads:   []contract.PlannedBead{readyBead("a", "First task")},
			Problem: contract.Problem{Problem: "brief file was missing"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := door.File(t.Context(), raw); err != nil {
			t.Fatalf("door.File: %v", err)
		}
		if len(store.beads) != 1 {
			t.Fatalf("filed beads = %d, want 1", len(store.beads))
		}
		got := out.String()
		for _, want := range []string{"demo: record " + events.RunProblem + ":", events.Path(r.Path), syscall.EISDIR.Error()} {
			if !strings.Contains(got, want) {
				t.Errorf("diagnostic %q missing %q", got, want)
			}
		}
		if strings.Contains(got, ": run ") {
			t.Errorf("diagnostic %q contains empty run placeholder", got)
		}
	})
}
