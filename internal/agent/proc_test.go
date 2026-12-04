package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// Kill on a run Wait has already reaped returns at once and leaves the run
// not killed.
func TestKillAfterWaitLeavesTheRunNotKilled(t *testing.T) {
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary")
	}
	r, err := (&Claude{Bin: bin}).Start(context.Background(), Spec{Model: "m", Prompt: "p", Confined: true, LogPath: filepath.Join(t.TempDir(), "run.log")})
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	start := time.Now()
	r.Kill()
	if d := time.Since(start); d > time.Second {
		t.Errorf("Kill took %v on a reaped run", d)
	}
	if r.Wait().Killed {
		t.Error("agentrun.Result.Killed is true for a run reaped before Kill")
	}
	p := r.(*proc)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.killed {
		t.Error("Kill marked a run killed after it was reaped")
	}
}

// Kill on a run whose main process exited by itself and was reaped, while
// wait is still parsing its log, kills what is left of its process group,
// returns without waiting for the parse, and leaves the result not killed.
func TestKillAfterExitKillsTheGroup(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep binary")
	}
	dir := t.TempDir()
	bin, childPID := filepath.Join(dir, "agent"), filepath.Join(dir, "child.pid")
	script := "#!/bin/sh\nsleep 30 </dev/null >/dev/null 2>&1 &\necho $! > " + childPID + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	parsing, release := make(chan struct{}), make(chan struct{})
	p, err := start(bin, nil, Spec{LogPath: filepath.Join(dir, "run.log")}, nil, func(string, *agentrun.Result, time.Time) {
		close(parsing)
		<-release
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	<-parsing
	b, err := os.ReadFile(childPID)
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := syscall.Kill(child, 0); err != nil {
		t.Fatalf("the child is gone before Kill: %v", err)
	}

	killed := make(chan struct{})
	go func() { p.Kill(); close(killed) }()
	select {
	case <-killed:
	case <-time.After(5 * time.Second):
		t.Error("Kill on a reaped run waited for wait to finish parsing")
	}
	// The killed child is reaped by init; give that time to show.
	for deadline := time.Now().Add(2 * time.Second); syscall.Kill(child, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("child %d of the run's process group outlived Kill", child)
			break
		}
	}
	close(release)
	if p.Wait().Killed {
		t.Error("agentrun.Result.Killed is true for a run that exited by itself")
	}
}

// Kill on a live run stops it and marks the result killed.
func TestKillLiveRun(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep binary")
	}
	// The adapter passes Claude's flags, which sleep rejects; the script ignores them.
	bin := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := (&Claude{Bin: bin}).Start(context.Background(), Spec{Model: "m", Prompt: "p", Confined: true, LogPath: filepath.Join(t.TempDir(), "run.log")})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r.Kill()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Kill took %v; SIGTERM should have stopped the run", d)
	}
	if !r.Wait().Killed {
		t.Error("agentrun.Result.Killed is false after Kill on a live run")
	}
}
