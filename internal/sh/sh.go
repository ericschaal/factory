// Package sh runs the external commands the factory drives (bd, git, gh) with
// a timeout on every call, so a hung command after a laptop wakes up costs one
// tick, not the dispatcher.
package sh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Timeout bounds every command.
var Timeout = 2 * time.Minute

// WaitDelay is how long Wait waits, once ctx is done or the process has
// exited, for output pipes something outside the group still holds.
const WaitDelay = 5 * time.Second

// Command is exec.CommandContext for every child process the dispatcher
// starts. The child leads its own process group, and when ctx is done the
// whole group is killed, not just the child: a grandchild left holding the
// output pipe would otherwise keep Wait blocked past the timeout and outlive
// it.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = WaitDelay
	return cmd
}

// Error is a failed command with its output.
type Error struct {
	Cmd    string
	Code   int
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		return fmt.Sprintf("%s: %v", e.Cmd, e.Err)
	}
	return fmt.Sprintf("%s (%s: %v)", trim(msg), e.Cmd, e.Err)
}

// Stderr longer than headBytes+tailBytes is cut to its first headBytes and last
// tailBytes: commands print their reason last, a docker build after all its
// progress output.
const (
	headBytes = 200
	tailBytes = 400
)

// trim keeps msg whole within headBytes+tailBytes, and otherwise its start and
// end joined by an ellipsis, cut on rune boundaries.
func trim(msg string) string {
	if len(msg) <= headBytes+tailBytes {
		return msg
	}
	head := headBytes
	for head > 0 && !utf8.RuneStart(msg[head]) {
		head--
	}
	tail := len(msg) - tailBytes
	for tail < len(msg) && !utf8.RuneStart(msg[tail]) {
		tail++
	}
	return msg[:head] + "\n…\n" + msg[tail:]
}

func (e *Error) Unwrap() error { return e.Err }

// Run runs name args in dir and returns stdout.
func Run(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, error) {
	return RunEnv(ctx, dir, nil, stdin, name, args...)
}

// RunEnv is Run with env, KEY=value, added to the environment.
func RunEnv(ctx context.Context, dir string, env []string, stdin []byte, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := Command(ctx, name, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), commandError(name, args, errb.String()+out.String(), err)
	}
	return out.Bytes(), nil
}

// RunTo streams stdout to dst and keeps a bounded diagnostic on failure.
func RunTo(ctx context.Context, dir string, dst io.Writer, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := Command(ctx, name, args...)
	cmd.Dir = dir
	stderr := &commandDiagnostic{}
	cmd.Stdout, cmd.Stderr = dst, stderr
	if err := cmd.Run(); err != nil {
		return commandError(name, args, stderr.buf.String(), err)
	}
	return nil
}

type commandDiagnostic struct {
	buf bytes.Buffer
}

func (d *commandDiagnostic) Write(p []byte) (int, error) {
	n := len(p)
	const budget = 8 << 10
	// Keep the end, where most commands explain an error after their progress.
	if n >= budget {
		d.buf.Reset()
		p = p[n-budget:]
	} else if extra := d.buf.Len() + n - budget; extra > 0 {
		d.buf.Next(extra)
	}
	d.buf.Write(p)
	return n, nil
}

func commandError(name string, args []string, output string, err error) *Error {
	code := -1
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code = ee.ExitCode()
	}
	return &Error{Cmd: name + " " + strings.Join(args, " "), Code: code, Stderr: output, Err: err}
}

// Code returns a command error's exit code, or 0.
func Code(err error) int {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Code
	}
	return 0
}
