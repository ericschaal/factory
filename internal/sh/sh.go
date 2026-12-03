// Package sh runs the external commands the factory drives (bd, git, gh) with
// a timeout on every call, so a hung command after a laptop wakes up costs one
// tick, not the dispatcher.
package sh

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Timeout bounds every command.
var Timeout = 2 * time.Minute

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
	if len(msg) > 600 {
		msg = msg[:600] + "…"
	}
	return fmt.Sprintf("%s (%s: %v)", msg, e.Cmd, e.Err)
}

// Run runs name args in dir and returns stdout.
func Run(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second // a child holding the pipe must not outlive the timeout
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		code := -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return out.Bytes(), &Error{Cmd: name + " " + strings.Join(args, " "), Code: code, Stderr: errb.String() + out.String(), Err: err}
	}
	return out.Bytes(), nil
}

// Code returns a command error's exit code, or 0.
func Code(err error) int {
	if e, ok := err.(*Error); ok {
		return e.Code
	}
	return 0
}
