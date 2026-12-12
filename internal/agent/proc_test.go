package agent

import (
	"context"
	"errors"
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

func TestWaitGroupAfterDeniedSignal(t *testing.T) {
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary")
	}
	cmd := exec.CommandContext(t.Context(), bin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := waitGroup(ctx, cmd.Process.Pid, syscall.EPERM); err != nil {
		t.Errorf("group already exited: %v", err)
	}
	cancel()
	if err := waitGroup(ctx, syscall.Getpgrp(), syscall.EPERM); !errors.Is(err, syscall.EPERM) {
		t.Errorf("unconfirmed exit: %v, want the signal error", err)
	}
}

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

// A clean agent exit still owns the lifetime of its child processes.
func TestWaitStopsDescendantsBeforeParsing(t *testing.T) {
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
	defer close(release)
	select {
	case <-parsing:
	case <-time.After(5 * time.Second):
		t.Fatal("process cleanup did not complete")
	}
	b, err := os.ReadFile(childPID)
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(child, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(child, syscall.SIGKILL)
		t.Fatalf("child %d remained after normal agent exit: %v", child, err)
	}

	done := make(chan struct{})
	go func() { p.Kill(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("Kill on a reaped run waited for log parsing")
	}
}

func TestStartRequiresAnOwnershipRecord(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not installed")
	}
	dir := t.TempDir()
	launched := filepath.Join(dir, "started")
	p, err := start(shell, []string{"-c", `touch "$1"`, "agent", launched}, Spec{LogPath: filepath.Join(dir, "run.log"), PIDPath: dir}, os.Environ(), func(string, *agentrun.Result, time.Time) {}, "")
	if err == nil {
		p.Wait()
		t.Error("start succeeded even though the PID path was a directory")
	}
	if _, err := os.Stat(launched); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("agent ran before its PID record could be written: %v", err)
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
