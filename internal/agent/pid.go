package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

// writePID writes a run's pid file: its pid, then the binary the adapter
// started, so KillStale knows the process to look for whatever the adapter,
// then the run's container when it has one.
func writePID(path string, pid int, bin, ctr string) error {
	b := fmt.Sprintf("%d\n%s\n", pid, filepath.Base(bin))
	if ctr != "" {
		b += ctr + "\n"
	}
	return writeRunFile(path, []byte(b))
}

// KillStale stops a run left behind by an earlier dispatcher, from its pid
// file, and removes its container. It reports whether a process or a
// container was found.
func KillStale(pidPath string) bool {
	found, _ := CleanupStale(context.Background(), pidPath)
	return found
}

// CleanupStale stops the recorded process or container. An error leaves its
// record in place and means the caller cannot yet assume the run has stopped.
func CleanupStale(ctx context.Context, pidPath string) (bool, error) {
	b, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	lines := strings.SplitN(strings.TrimSpace(string(b)), "\n", 3)
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	pidLine, bin, ctr := strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]), strings.TrimSpace(lines[2])
	if bin == "" {
		bin = "claude" // a record from before adapters wrote their binary
	}
	pid, err := strconv.Atoi(pidLine)
	if err != nil || pid < 0 {
		return false, fmt.Errorf("invalid pid in %s", pidPath)
	}
	var found bool
	var groupErr error
	if pid > 0 {
		found, groupErr = stopStaleGroup(ctx, pidPath, pid, bin)
		if !found && groupErr == nil && ctr == "" {
			if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
				groupErr = fmt.Errorf("cannot verify ownership of process group %d", pid)
			}
		}
	}
	var containerErr error
	if ctr != "" {
		var removed bool
		removed, containerErr = removeContainer(ctx, ctr)
		found = found || removed
	}
	if err := errors.Join(groupErr, containerErr); err != nil {
		return found, err
	}
	if found || ctr != "" {
		if err := os.Remove(pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return found, err
		}
	}
	return found, nil
}

func stopStaleGroup(ctx context.Context, pidPath string, pid int, bin string) (bool, error) {
	st, err := os.Stat(pidPath)
	if err != nil {
		return false, err
	}
	found, err := checkRun(ctx, pid, bin, st.ModTime())
	if err != nil || !found {
		return found, err
	}
	err = stopGroup(ctx, pid, syscall.SIGTERM, 10*time.Second)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = stopGroup(ctx, pid, syscall.SIGKILL, 2*time.Second)
	}
	return true, err
}

func signalGroup(pgid int, signal syscall.Signal) error {
	err := syscall.Kill(-pgid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func stopGroup(ctx context.Context, pgid int, sig syscall.Signal, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return waitGroup(ctx, pgid, syscall.Kill(-pgid, sig))
}

// macOS can return EPERM while the last member of a group is exiting,
// both on the signal and on a subsequent probe. Only ESRCH confirms exit.
func waitGroup(ctx context.Context, pgid int, err error) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		switch {
		case errors.Is(err, syscall.ESRCH):
			return nil
		case err != nil && !errors.Is(err, syscall.EPERM):
			return err
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("confirm process group %d exited: %w", pgid, err)
			}
			return ctx.Err()
		case <-ticker.C:
			err = syscall.Kill(-pgid, 0)
		}
	}
}

// isRun reports whether pid is a live process whose command names bin and
// that started within a minute before its pid file was written.
func isRun(pid int, bin string, written time.Time) bool {
	ok, _ := checkRun(context.Background(), pid, bin, written)
	return ok
}

func checkRun(ctx context.Context, pid int, bin string, written time.Time) (bool, error) {
	cmd := sh.Command(ctx, "ps", "-o", "lstart=,command=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C") // lstart in the layout parsed below, whatever the locale
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if status, ok := errors.AsType[*exec.ExitError](err); ok && status.ExitCode() == 1 && len(out) == 0 && len(status.Stderr) == 0 {
			return false, nil // ps found no matching process
		}
		return false, fmt.Errorf("check run process %d: %w", pid, err)
	}
	line := strings.TrimSpace(string(out))
	if len(line) < 24 || !strings.Contains(line[24:], bin) {
		return false, nil
	}
	started, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(line[:24]), " "), time.Local)
	if err != nil {
		return false, nil
	}
	d := written.Sub(started)
	return d > -5*time.Second && d < time.Minute, nil
}
