package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

// Interactive is a Backend that also opens live sessions: the provider's
// own terminal UI, in a container.
type Interactive interface {
	// NeedsTerminal reports whether a session cannot run off a terminal.
	NeedsTerminal() bool
	// Prepare readies the volume of a live session's container, c.
	Prepare(ctx context.Context, c *Container) error
	// Interactive is the docker command that runs s, started with its skill
	// and prompt, in the container name of s.Container.
	Interactive(s Spec, name string, tty bool) (*exec.Cmd, error)
	// End saves what the session left in c, once its container is gone,
	// with its transcripts in the host files main and subagents.
	End(c *Container, main, subagents string) error
	// ReadSession reads the session's token usage from the files End wrote:
	// the terminal owns stdout, so there is no log to parse. Its Err is an
	// *agentrun.LimitError when the last answer of the provider was a usage
	// limit. A file that is missing counts for nothing.
	ReadSession(transcripts ...string) (agentrun.Result, error)
}

// sessionZone is the time zone of a live session, whatever its image's: a
// limit's message may give its reset time as a time of day only, and nothing
// in a transcript says in which zone.
const sessionZone = "TZ=UTC"

// interactive is the docker command that runs a live session of provider
// own, whose command, variables and mounts these are, in c's container
// name, on this process's terminal when tty: there is no session on the
// host. The container has every sign-in c holds, and the caller removes it
// by name however the session ends.
func (c *Container) interactive(own, name string, tty bool, cmd, vars []string, mounts []container.SubpathMount) (*exec.Cmd, error) {
	cmd, vars, mounts = c.others(own, cmd, vars, mounts)
	vars = append(vars, sessionZone)
	var names []string
	for _, kv := range vars {
		k, _, _ := strings.Cut(kv, "=")
		names = append(names, k)
	}
	attach := "stdin"
	if tty {
		attach = "tty"
	}
	docker, err := container.AgentArgs(container.Agent{RunID: c.RunID, Home: c.Home, Name: name, Image: c.Image, Mirror: c.Mirror,
		Env: names, Mounts: mounts, Limits: c.Limits, Cmd: cmd, Attach: attach})
	if err != nil {
		return nil, err
	}
	env, err := container.HostEnv(os.Environ(), vars)
	if err != nil {
		return nil, err
	}
	run := exec.Command("docker", docker...)
	run.Env = env
	return run, nil
}

// prepareSession readies c's volume for a live session of provider own: its
// sign-in, by signIn, the other providers' sign-ins c holds, the relay to
// its tools, and the settings that skip Claude Code's first-run screens.
func (c *Container) prepareSession(ctx context.Context, own string, signIn func(context.Context) error) error {
	if err := c.check(ctx); err != nil {
		return err
	}
	if err := signIn(ctx); err != nil {
		return err
	}
	if err := c.seedOthers(ctx, own); err != nil {
		return err
	}
	return c.sessionStep(ctx, container.SessionSeedArgs)
}

func (c *Container) sessionStep(ctx context.Context, step func(container.Step) ([]string, error)) error {
	args, err := step(c.step())
	if err != nil {
		return err
	}
	if err := (container.Docker{}).Run(ctx, args...); err != nil {
		return fmt.Errorf("readying the session's volume: %w", err)
	}
	return nil
}

// saveRefreshed saves the Codex sign-in a live session in c refreshed,
// whichever provider it ran on.
func (c *Container) saveRefreshed() error {
	if c.CodexAuth == "" {
		return nil
	}
	if err := c.saveCodex(); err != nil {
		return fmt.Errorf("saving the sign-in codex refreshed: %w", err)
	}
	return nil
}

// keepTranscript writes what step prints from c's volume to the host file.
func (c *Container) keepTranscript(file string, step func(container.Step) ([]string, error)) error {
	ctx, cancel := context.WithTimeout(context.Background(), stepDeadline+removeTimeout)
	defer cancel()
	args, err := step(c.step())
	if err == nil {
		err = os.MkdirAll(filepath.Dir(file), 0o755)
	}
	if err == nil {
		err = container.Docker{}.OutputFile(ctx, file, args...)
	}
	if err != nil {
		return fmt.Errorf("copying the transcript to %s: %w", file, err)
	}
	return nil
}

// readTranscripts calls line with each line of the files, skipping the
// missing ones.
func readTranscripts(files []string, line func([]byte)) error {
	var errs []error
	for _, path := range files {
		f, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, scanLog(f, line))
		f.Close()
	}
	return errors.Join(errs...)
}

// lastAnswer is the provider's last answer in a live session, by time,
// since its threads and subagents answer side by side and are read one
// after another: a limit, or nil for an answer from the model.
type lastAnswer struct {
	at    time.Time
	limit *agentrun.LimitError
}

func (l *lastAnswer) add(at time.Time, limit *agentrun.LimitError) {
	if at.Before(l.at) {
		return
	}
	if limit != nil {
		limit.At = at
	}
	l.at, l.limit = at, limit
}

// err is the limit the session ended at, or nil.
func (l *lastAnswer) err() error {
	if l.limit == nil {
		return nil
	}
	return l.limit
}
