package dispatch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/sh"
)

// setupTimeout bounds the repo's setup command in a new worktree.
const setupTimeout = 20 * time.Minute

// errStopped is a setup that finished after its run was stopped: the agent
// is not started.
var errStopped = errors.New("the run was stopped during setup")

// setupRun is a run's agent.Run while the repo's setup command readies its
// new worktree. Setup runs on its own goroutine, so the tick goes on while it
// does; the agent starts when it succeeds. Kill stops whichever is running.
type setupRun struct {
	stop  context.CancelFunc // kills the setup's process group
	ready chan struct{}      // closed when setup is over: agent or err is set
	mu    sync.Mutex
	// killed, agent and err are set under mu, so a Kill while the agent
	// starts cannot miss it.
	killed bool
	agent  agent.Run
	err    error // why no agent started
}

// setUp starts command in spec.Dir, then the agent for spec on model.
func (d *Dispatcher) setUp(ctx context.Context, model string, spec agent.Spec, command string) *setupRun {
	// Only Kill stops setup: the dispatcher stopping stops its runs.
	setupCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s := &setupRun{stop: stop, ready: make(chan struct{})}
	go func() {
		out, err := runSetup(setupCtx, spec.Dir, command, setupTimeout)
		stop()
		s.mu.Lock()
		killed := s.killed
		s.mu.Unlock()
		switch {
		case killed:
			err = errStopped
		case err != nil:
			err = fmt.Errorf("setup %q failed: %v: %s", command, err, oneLine(out, 400))
		}
		var a agent.Run
		if err == nil {
			a, err = d.start(ctx, model, spec)
		}
		s.mu.Lock()
		s.agent, s.err = a, err
		killed = s.killed
		s.mu.Unlock()
		close(s.ready)
		if killed && a != nil {
			a.Kill()
		}
	}()
	return s
}

func (s *setupRun) Wait() agentrun.Result {
	<-s.ready
	if s.agent == nil {
		return agentrun.Result{}
	}
	return s.agent.Wait()
}

func (s *setupRun) Kill() {
	s.mu.Lock()
	s.killed = true
	a := s.agent
	s.mu.Unlock()
	s.stop()
	if a != nil {
		a.Kill()
	}
}

func (s *setupRun) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agent == nil {
		return 0
	}
	return s.agent.PID()
}

// settingUp reports whether run is still in its setup.
func settingUp(run agent.Run) bool {
	s, ok := run.(*setupRun)
	if !ok {
		return false
	}
	select {
	case <-s.ready:
		return false
	default:
		return true
	}
}

// setupErr is why run, set up first, started no agent, once Wait has
// returned; nil for a run without setup or whose agent started.
func setupErr(run agent.Run) error {
	if s, ok := run.(*setupRun); ok {
		return s.err
	}
	return nil
}

// runSetup runs command in dir, its whole process group killed when ctx ends
// or after timeout.
func runSetup(ctx context.Context, dir, command string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := sh.Command(ctx, "sh", "-c", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out after %s", timeout)
	}
	return string(out), err
}
