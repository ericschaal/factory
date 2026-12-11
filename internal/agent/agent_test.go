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

func TestIsRunRejectsOtherProcesses(t *testing.T) {
	// The test binary is not a claude process.
	if isRun(os.Getpid(), "claude", time.Now()) {
		t.Fatal("matched a non-claude process")
	}
	if KillStale(filepath.Join(t.TempDir(), "missing.pid")) {
		t.Fatal("missing pid file")
	}
}

// KillStale stops a leftover run of whichever binary its adapter started.
func TestKillStaleAnyAdapter(t *testing.T) {
	bin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	cmd := exec.Command(bin, "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // KillStale signals the group
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	pidFile := filepath.Join(t.TempDir(), "run.pid")

	writeFile(t, pidFile, strconv.Itoa(cmd.Process.Pid))
	if KillStale(pidFile) {
		t.Fatal("a pid file with no binary is Claude's, and sleep is not claude")
	}
	if err := writePID(pidFile, cmd.Process.Pid, bin, ""); err != nil {
		t.Fatal(err)
	}
	if !KillStale(pidFile) {
		t.Fatal("did not find the sleep run")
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
