package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// start launches bin in its own process group, so Kill stops everything it
// started, with its output in s.LogPath, and writes its pid file. parse reads
// the log when the run exits.
func start(bin string, args []string, s Spec, env []string, parse func(path string, r *Result, now time.Time)) (*proc, error) {
	if err := os.MkdirAll(filepath.Dir(s.LogPath), 0o755); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = s.Dir
	cmd.Env = append(append(os.Environ(), s.Env...), env...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	if s.PIDPath != "" {
		writePID(s.PIDPath, cmd.Process.Pid, bin)
	}
	r := &proc{cmd: cmd, log: logf, spec: s, parse: parse, done: make(chan struct{})}
	go r.wait()
	return r, nil
}

type proc struct {
	cmd    *exec.Cmd
	log    *os.File
	spec   Spec
	parse  func(path string, r *Result, now time.Time)
	done   chan struct{}
	res    Result
	mu     sync.Mutex
	killed bool
	reaped bool // cmd.Wait has returned: the pid may belong to another process
}

func (p *proc) wait() {
	err := p.cmd.Wait()
	p.mu.Lock()
	p.reaped = true
	p.mu.Unlock()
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
	p.parse(p.spec.LogPath, &res, time.Now())
	if res.SessionID == "" {
		res.SessionID = p.spec.SessionID
	}
	p.mu.Lock()
	res.Killed = p.killed
	p.mu.Unlock()
	p.res = res
	close(p.done)
}

func (p *proc) Wait() Result { <-p.done; return p.res }
func (p *proc) PID() int     { return p.cmd.Process.Pid }

// Kill signals the run's process group only while wait has not marked it
// reaped, holding p.mu so wait cannot mark it in between. Once reaped, the
// pid may belong to something else, so Kill sends nothing and leaves the
// result not killed.
func (p *proc) Kill() {
	if !p.signal(syscall.SIGTERM) {
		return
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		// Sent only if wait has not reaped the run in the meantime.
		p.signal(syscall.SIGKILL)
		<-p.done
	}
}

// signal sends sig to the run's process group and marks it killed, unless
// wait has marked it reaped. It reports whether it sent sig.
func (p *proc) signal(sig syscall.Signal) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reaped {
		return false
	}
	p.killed = true
	_ = syscall.Kill(-p.cmd.Process.Pid, sig)
	return true
}
