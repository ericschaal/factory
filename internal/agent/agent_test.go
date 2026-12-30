package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

func TestCheckRunRejectsOtherProcesses(t *testing.T) {
	// The test binary is not a claude process.
	if found, err := checkRun(t.Context(), os.Getpid(), "claude", time.Now()); found || err != nil {
		t.Fatalf("checkRun for a non-claude process = %v, %v, want false, nil", found, err)
	}
	if found, err := CleanupStale(t.Context(), filepath.Join(t.TempDir(), "missing.pid")); found || err != nil {
		t.Fatalf("cleanup with missing pid file = %v, %v, want false, nil", found, err)
	}
}

// CleanupStale stops a leftover run of whichever binary its adapter started.
func TestCleanupStaleAnyAdapter(t *testing.T) {
	bin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	cmd := exec.Command(bin, "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // CleanupStale signals the group
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	pidFile := filepath.Join(t.TempDir(), "run.pid")

	writeFile(t, pidFile, strconv.Itoa(cmd.Process.Pid))
	if found, _ := CleanupStale(t.Context(), pidFile); found {
		t.Fatal("a pid file with no binary is Claude's, and sleep is not claude")
	}
	if err := writePID(pidFile, cmd.Process.Pid, bin, ""); err != nil {
		t.Fatal(err)
	}
	if found, err := CleanupStale(t.Context(), pidFile); !found || err != nil {
		t.Fatalf("cleanup of sleep run = %v, %v, want true, nil", found, err)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the run is still alive")
	}
}

func TestBackends(t *testing.T) {
	for _, c := range []struct {
		provider string
		want     bool
	}{
		{"claude", true},
		{"agy", true},
		{"codex", true},
		{"nosuch", false},
		{"", false},
	} {
		t.Run(c.provider, func(t *testing.T) {
			be, ok := Backends()[c.provider]
			if ok != c.want || ok && be == nil {
				t.Fatalf("Backends()[%q] = %v, %v; want present %v", c.provider, be, ok, c.want)
			}
		})
	}
}

// limitOf is the limit r reports, nil if none.
func limitOf(r agentrun.Result) *agentrun.LimitError {
	var l *agentrun.LimitError
	if errors.As(r.Err, &l) {
		return l
	}
	return nil
}

// resetOf is when the limit r reports resets, zero if none.
func resetOf(r agentrun.Result) time.Time {
	if l := limitOf(r); l != nil {
		return l.Reset
	}
	return time.Time{}
}

// lineOf is the line the limit r reports was read from, "" if none.
func lineOf(r agentrun.Result) string {
	if l := limitOf(r); l != nil {
		return l.Line
	}
	return ""
}

// writeFile writes body to path, creating its directories.
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
