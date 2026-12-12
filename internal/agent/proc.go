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
		if _, err := CleanupStale(context.Background(), s.PIDPath); err != nil {
			logf.Close()
			return nil, fmt.Errorf("%w: clean up previous run attempt: %w", agentrun.ErrCleanup, err)
		}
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
		// The container name is known before Docker starts.
		if err := writePID(s.PIDPath, 0, bin, ctr); err != nil {
			logf.Close()
			return nil, fmt.Errorf("record run before launch: %w", err)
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
		if s.PIDPath != "" {
			_ = os.Remove(s.PIDPath)
		}
		logf.Close()
		return nil, err
	}
	if s.PIDPath != "" {
		if err := writePID(s.PIDPath, cmd.Process.Pid, bin, ctr); err != nil {
			signalErr := signalGroup(cmd.Process.Pid, syscall.SIGKILL)
			waitErr := cmd.Wait()
			if _, ok := errors.AsType[*exec.ExitError](waitErr); ok {
				waitErr = nil // a killed child is expected to exit nonzero
			}
			groupErr := terminateGroup(cmd.Process.Pid)
			_, cleanupErr := CleanupStale(context.Background(), s.PIDPath)
			if ctr == "" && signalErr == nil && groupErr == nil && waitErr == nil {
				_ = os.Remove(s.PIDPath)
			}
			logf.Close()
			err = fmt.Errorf("record launched process: %w", err)
			if cleanup := errors.Join(signalErr, waitErr, groupErr, cleanupErr); cleanup != nil {
				return nil, fmt.Errorf("%w: %w", agentrun.ErrCleanup, errors.Join(err, cleanup))
			}
			return nil, err
		}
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
	cmd          *exec.Cmd
	pgid         int // the run's process group: its leader is cmd
	log          *os.File
	spec         Spec
	parse        func(path string, r *agentrun.Result, now time.Time)
	ctr          string // the run's container, or ""
	attempt      *runAttempt
	removed      bool // wait removed the container; read after done closes
	groupStopped bool
	retryRemoval sync.Once
	done         chan struct{}
	res          agentrun.Result
	mu           sync.Mutex
	killed       bool
	reaped       bool // cmd.Wait has returned
}

func (p *proc) wait() {
	err := p.cmd.Wait()
	p.mu.Lock()
	p.reaped = true
	p.mu.Unlock()
	groupErr := terminateGroup(p.pgid)
	p.groupStopped = groupErr == nil
	if groupErr != nil {
		fmt.Fprintf(p.log, factoryNote+"stopping process group %d: %v\n", p.pgid, groupErr)
	}
	p.removed = p.removeContainer(p.log)
	p.log.Close()
	if p.groupStopped && p.removed {
		p.removePID()
	}
	res := agentrun.Result{}
	if err != nil {
		res.ExitCode = -1
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			res.ExitCode = ee.ExitCode()
		}
	}
	p.parse(p.spec.LogPath, &res, time.Now())
	if !p.groupStopped || !p.removed {
		res.Err = errors.Join(res.Err, agentrun.ErrCleanup)
	}
	if res.SessionID == "" && !reviews(p.spec) {
		res.SessionID = p.spec.SessionID
	}
	p.mu.Lock()
	res.Killed = p.killed
	p.mu.Unlock()
	if p.attempt != nil {
		p.attempt.Complete = p.groupStopped && p.removed
		p.attempt.Killed, p.attempt.ExitCode = res.Killed, res.ExitCode
		if err := p.attempt.save(p.spec.LogPath); err != nil {
			note(p.spec.LogPath, "recording run exit: %v", err)
		}
	}
	p.res = res
	close(p.done)
}

func (p *proc) Wait() agentrun.Result { <-p.done; return p.res }
func (p *proc) PID() int              { return p.cmd.Process.Pid }

func terminateGroup(pgid int) error {
	if err := signalGroup(pgid, syscall.SIGKILL); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return waitGroup(ctx, pgid)
}

func (p *proc) removePID() {
	if p.spec.PIDPath != "" {
		_ = os.Remove(p.spec.PIDPath)
	}
}

// Kill requests termination. wait owns the final process group cleanup.
func (p *proc) Kill() {
	p.mu.Lock()
	if p.reaped {
		p.mu.Unlock()
		return
	}
	p.killed = true
	_ = signalGroup(p.pgid, syscall.SIGTERM)
	p.mu.Unlock()

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		p.mu.Lock()
		if !p.reaped {
			_ = signalGroup(p.pgid, syscall.SIGKILL)
		}
		p.mu.Unlock()
		<-p.done
	}
	if !p.removed {
		p.retryRemoval.Do(func() {
			if f, err := os.OpenFile(p.spec.LogPath, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
				if p.removeContainer(f) && p.groupStopped {
					p.removePID()
				}
				f.Close()
			}
		})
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
	if _, err := removeContainer(context.Background(), p.ctr); err != nil {
		fmt.Fprintf(log, factoryNote+"removing container %s: %v\n", p.ctr, err)
		return false
	}
	return true
}
