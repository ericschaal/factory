package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

// Claude runs Claude Code headless: claude -p.
type Claude struct {
	Bin string // default "claude"
}

func (c *Claude) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "claude"
}

// Args builds the command line for a spec.
func (c *Claude) Args(s Spec) []string {
	args := []string{"-p", "--model", s.Model, "--output-format", "stream-json", "--verbose"}
	if s.Resume {
		args = append(args, "--resume", s.SessionID)
	} else if s.SessionID != "" {
		args = append(args, "--session-id", s.SessionID)
	}
	if s.PluginDir != "" {
		args = append(args, "--plugin-dir", s.PluginDir)
	}
	for _, d := range s.AddDirs {
		args = append(args, "--add-dir", d)
	}
	if len(s.AllowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(s.AllowedTools, ","))
	}
	// The prompt goes after "--": --allowedTools otherwise swallows it.
	return append(args, "--", s.Prompt)
}

// Start launches the run in its own process group, so Kill stops everything it
// started, and writes its pid file.
func (c *Claude) Start(ctx context.Context, s Spec) (Run, error) {
	if err := os.MkdirAll(filepath.Dir(s.LogPath), 0o755); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(c.bin(), c.Args(s)...)
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(), s.Env...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	if s.PIDPath != "" {
		_ = os.WriteFile(s.PIDPath, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
	}
	r := &proc{cmd: cmd, log: logf, spec: s, done: make(chan struct{})}
	go r.wait()
	return r, nil
}

type proc struct {
	cmd    *exec.Cmd
	log    *os.File
	spec   Spec
	done   chan struct{}
	res    Result
	mu     sync.Mutex
	killed bool
}

func (p *proc) wait() {
	err := p.cmd.Wait()
	p.log.Close()
	if p.spec.PIDPath != "" {
		_ = os.Remove(p.spec.PIDPath)
	}
	res := Result{}
	if err != nil {
		res.ExitCode = -1
		if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		}
	}
	ParseLog(p.spec.LogPath, &res, time.Now())
	p.mu.Lock()
	res.Killed = p.killed
	p.mu.Unlock()
	p.res = res
	close(p.done)
}

func (p *proc) Wait() Result { <-p.done; return p.res }
func (p *proc) PID() int     { return p.cmd.Process.Pid }

func (p *proc) Kill() {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	KillGroup(p.cmd.Process.Pid)
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	}
}

// KillGroup stops a process group: SIGTERM, then SIGKILL after a grace period.
func KillGroup(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	go func() {
		time.Sleep(10 * time.Second)
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}()
}

// KillStale stops a run left behind by an earlier dispatcher, from its pid
// file. It reports whether a process was found.
func KillStale(pidPath string) bool {
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return false
	}
	_ = os.Remove(pidPath)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return false
	}
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	time.Sleep(2 * time.Second)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	return true
}

// Ask runs a one-shot prompt with no tools.
func (c *Claude) Ask(ctx context.Context, dir, model, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin(), "-p", "--model", model, "--tools", "", "--", prompt)
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		msg := ""
		if ee, ok := err.(*exec.ExitError); ok {
			msg = string(ee.Stderr)
		}
		return "", &sh.Error{Cmd: "claude -p (helper)", Err: err, Stderr: msg + string(out)}
	}
	s := strings.TrimSpace(string(out))
	if IsLimit(s) && len(s) < 300 {
		return "", fmt.Errorf("claude helper: %s", s)
	}
	return s, nil
}
