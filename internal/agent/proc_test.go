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
)

// Kill on a run Wait has already reaped sends no signal: the pid may have
// been reused. It returns at once and leaves the run not killed.
func TestKillAfterWaitSendsNothing(t *testing.T) {
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary")
	}
	r, err := (&Claude{Bin: bin}).Start(context.Background(), Spec{Model: "m", Prompt: "p", LogPath: filepath.Join(t.TempDir(), "run.log")})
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
		t.Error("Result.Killed is true for a run reaped before Kill")
	}
	p := r.(*proc)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.killed {
		t.Error("Kill went on to the signal path after the run was reaped")
	}
}

// Kill on a run that exited by itself and was reaped, while wait is still
// parsing its log, sends no signal and leaves the result not killed. The run
// leaves a child in its process group, so a signal to the group would show.
func TestKillWhileParsingSendsNothing(t *testing.T) {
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
	p, err := start(bin, nil, Spec{LogPath: filepath.Join(dir, "run.log")}, nil, func(path string, r *Result, now time.Time) {
		close(parsing)
		<-release
		ParseLog(path, r, now)
	})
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

	killed := make(chan struct{})
	go func() { p.Kill(); close(killed) }()
	select {
	case <-killed:
	case <-time.After(5 * time.Second):
		t.Error("Kill on a reaped run waited for wait to finish parsing")
	}
	// A signalled child exits and is reaped by init; give that time to show.
	for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(child, 0); err != nil {
			t.Errorf("the run's process group was signalled after the reap: child %d is gone (%v)", child, err)
			break
		}
	}
	close(release)
	if p.Wait().Killed {
		t.Error("Result.Killed is true for a run that exited by itself")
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
	r, err := (&Claude{Bin: bin}).Start(context.Background(), Spec{Model: "m", Prompt: "p", LogPath: filepath.Join(t.TempDir(), "run.log")})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r.Kill()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Kill took %v; SIGTERM should have stopped the run", d)
	}
	if !r.Wait().Killed {
		t.Error("Result.Killed is false after Kill on a live run")
	}
}
