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

	if os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644); KillStale(pidFile) {
		t.Fatal("a pid file with no binary is Claude's, and sleep is not claude")
	}
	writePID(pidFile, cmd.Process.Pid, bin)
	if !KillStale(pidFile) {
		t.Fatal("did not find the sleep run")
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the run is still alive")
	}
}

func TestSplit(t *testing.T) {
	for _, c := range []struct{ id, provider, model string }{
		{"claude:claude-opus-5-5", "claude", "claude-opus-5-5"},
		{"codex:gpt-5:high", "codex", "gpt-5:high"},
		{"opus", "", "opus"},
		{"", "", ""},
	} {
		t.Run(c.id, func(t *testing.T) {
			if p, m := Split(c.id); p != c.provider || m != c.model {
				t.Errorf("Split(%q) = %q, %q; want %q, %q", c.id, p, m, c.provider, c.model)
			}
		})
	}
}

func TestBackends(t *testing.T) {
	for _, c := range []struct {
		provider string
		want     bool
	}{
		{"claude", true},
		{"agy", true},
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
func limitOf(r Result) *LimitError {
	var l *LimitError
	if errors.As(r.Err, &l) {
		return l
	}
	return nil
}

// resetOf is when the limit r reports resets, zero if none.
func resetOf(r Result) time.Time {
	if l := limitOf(r); l != nil {
		return l.Reset
	}
	return time.Time{}
}

// lineOf is the line the limit r reports was read from, "" if none.
func lineOf(r Result) string {
	if l := limitOf(r); l != nil {
		return l.Line
	}
	return ""
}
