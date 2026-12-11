package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/sh"
)

// start launches bin with environment env, in its own process group so Kill
// stops everything it started, with its output in s.LogPath, and writes its
// pid file. When the run exits, parse reads the log. ctr, unless it is "",
// is the run's container, which bin (the docker CLI) runs: the run's exit
// and Kill remove it, so it never outlives the CLI, and the pid file names
// it for KillStale.
func start(bin string, args []string, s Spec, env []string, parse func(path string, r *agentrun.Result, now time.Time), ctr string) (*proc, error) {
	if err := os.MkdirAll(filepath.Dir(s.LogPath), 0o755); err != nil {
		return nil, err
	}
	// A resumed run appends to the log of the turns before it.
	logf, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	var attempt *runAttempt
	if s.PIDPath != "" {
		st, err := logf.Stat()
		if err != nil {
			logf.Close()
			return nil, fmt.Errorf("check run log before launch: %w", err)
		}
		attempt = &runAttempt{Start: st.Size()}
		if err := attempt.save(s.LogPath); err != nil {
			logf.Close()
			return nil, fmt.Errorf("record run attempt before launch: %w", err)
		}
	}
	// Kill stops the run, not a context: this one is never done.
	cmd := sh.Command(context.Background(), bin, args...)
	if ctr == "" {
		cmd.Dir = s.Dir
	}
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	if s.PIDPath != "" {
		writePID(s.PIDPath, cmd.Process.Pid, bin, ctr)
	}
	r := &proc{cmd: cmd, pgid: cmd.Process.Pid, log: logf, spec: s, parse: parse, ctr: ctr, attempt: attempt, done: make(chan struct{})}
	go r.wait()
	return r, nil
}

// factoryNote starts each line the factory itself writes in a run's log,
// where the lead reads it.
const factoryNote = "factory: "

// note appends a line of the factory's to the run's log at path.
func note(path, format string, args ...any) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, factoryNote+format+"\n", args...)
}

type proc struct {
	cmd     *exec.Cmd
	pgid    int // the run's process group: its leader is cmd
	log     *os.File
	spec    Spec
	parse   func(path string, r *agentrun.Result, now time.Time)
	ctr     string // the run's container, or ""
	attempt *runAttempt
	// removed: wait removed the container, or there was none. Read after
	// done is closed.
	removed bool
	done    chan struct{}
	res     agentrun.Result
	mu      sync.Mutex
	killed  bool
	reaped  bool // cmd.Wait has returned
	// leftovers: the group still had members when cmd.Wait returned. An
	// empty group's id is free for reuse.
	leftovers bool
}

func (p *proc) wait() {
	err := p.cmd.Wait()
	p.mu.Lock()
	p.reaped = true
	p.leftovers = syscall.Kill(-p.pgid, 0) == nil
	p.mu.Unlock()
	p.removed = p.removeContainer(p.log)
	p.log.Close()
	// A container that could not be removed keeps the pid file, for
	// KillStale.
	if p.spec.PIDPath != "" && p.removed {
		_ = os.Remove(p.spec.PIDPath)
	}
	res := agentrun.Result{}
	if err != nil {
		res.ExitCode = -1
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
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
	if p.attempt != nil {
		p.attempt.Complete, p.attempt.Killed, p.attempt.ExitCode = true, res.Killed, res.ExitCode
		if err := p.attempt.save(p.spec.LogPath); err != nil {
			note(p.spec.LogPath, "recording run exit: %v", err)
		}
	}
	p.res = res
	close(p.done)
}

func (p *proc) Wait() agentrun.Result { <-p.done; return p.res }
func (p *proc) PID() int              { return p.cmd.Process.Pid }

// Kill stops the run's process group: SIGTERM to all of it, then SIGKILL to
// whatever is left once the main process has exited, or 10 seconds on. A run
// whose main process wait has already reaped is not marked killed; what was
// left of its group then gets SIGKILL at once. POSIX does not reuse a group's
// id while it has members, so that signal goes only to a group that still
// had members at the reap; one that has emptied since is a rare reuse risk
// this accepts.
func (p *proc) Kill() {
	p.mu.Lock()
	reaped, leftovers := p.reaped, p.leftovers
	if !reaped {
		// Under p.mu, so wait marks the run killed only if it was signalled
		// before the reap.
		p.killed = true
		_ = syscall.Kill(-p.pgid, syscall.SIGTERM)
	}
	p.mu.Unlock()
	if reaped {
		// wait removes the container.
		if leftovers {
			_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
		}
		return
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
	}
	// wait has reaped the main process, or is about to: the group's id is
	// still the run's while members remain.
	_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
	<-p.done
	if !p.removed {
		if f, err := os.OpenFile(p.spec.LogPath, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			p.removeContainer(f)
			f.Close()
		}
	}
}

// removeContainer removes the run's container, if it has one: the docker CLI
// proxies SIGTERM to it, but one killed outright leaves it running. It
// reports whether the container is gone, and writes why not to log, the
// run's log, where the lead reads it.
func (p *proc) removeContainer(log io.Writer) bool {
	if p.ctr == "" {
		return true
	}
	if _, err := removeContainer(p.ctr); err != nil {
		fmt.Fprintf(log, factoryNote+"removing container %s: %v\n", p.ctr, err)
		return false
	}
	return true
}
