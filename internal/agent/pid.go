package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

// writePID writes a run's pid file: its pid, then the binary the adapter
// started, so KillStale knows the process to look for whatever the adapter.
func writePID(path string, pid int, bin string) {
	_ = os.WriteFile(path, []byte(fmt.Sprintf("%d\n%s\n", pid, filepath.Base(bin))), 0o644)
}

// KillStale stops a run left behind by an earlier dispatcher, from its pid
// file. It reports whether a process was found.
func KillStale(pidPath string) bool {
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return false
	}
	pidLine, bin, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(pidLine))
	if err != nil || pid <= 0 {
		return false
	}
	// A pid file from before adapters recorded their binary was Claude's.
	if bin = strings.TrimSpace(bin); bin == "" {
		bin = "claude"
	}
	// After a reboot the pid may belong to something else: only signal it if
	// it is still that run, a process of the adapter's binary that started
	// when the pid file was written.
	st, err := os.Stat(pidPath)
	if err != nil {
		return false
	}
	written := st.ModTime()
	if !isRun(pid, bin, written) {
		return false
	}
	_ = os.Remove(pidPath)
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	for i := 0; i < 20 && isRun(pid, bin, written); i++ {
		time.Sleep(500 * time.Millisecond)
	}
	if isRun(pid, bin, written) {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	return true
}

// isRun reports whether pid is a live process whose command names bin and
// that started within a minute before its pid file was written.
func isRun(pid int, bin string, written time.Time) bool {
	cmd := sh.Command(context.Background(), "ps", "-o", "lstart=,command=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C") // lstart in the layout parsed below, whatever the locale
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	line := strings.TrimSpace(string(out))
	if len(line) < 24 || !strings.Contains(line[24:], bin) {
		return false
	}
	started, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(line[:24]), " "), time.Local)
	if err != nil {
		return false
	}
	d := written.Sub(started)
	return d > -5*time.Second && d < time.Minute
}
