package sh

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}
	cases := []struct {
		name     string
		script   string
		stdin    []byte
		wantOut  string
		wantCode int
		wantErr  string // substring of Error.Stderr; empty means no error
	}{
		{name: "success", script: "echo hello", wantOut: "hello\n"},
		{name: "stdin", script: "cat", stdin: []byte("piped"), wantOut: "piped"},
		{name: "failure", script: "echo partial; echo boom >&2; exit 3", wantOut: "partial\n", wantCode: 3, wantErr: "boom"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := Run(context.Background(), t.TempDir(), c.stdin, "sh", "-c", c.script)
			if string(out) != c.wantOut {
				t.Errorf("stdout = %q, want %q", out, c.wantOut)
			}
			if got := Code(err); got != c.wantCode {
				t.Errorf("Code = %d, want %d", got, c.wantCode)
			}
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("err = %v (%T), want *Error", err, err)
			}
			if !strings.Contains(e.Stderr, c.wantErr) {
				t.Errorf("Stderr = %q, want it to contain %q", e.Stderr, c.wantErr)
			}
			if !strings.HasPrefix(e.Cmd, "sh -c ") {
				t.Errorf("Cmd = %q, want the command line", e.Cmd)
			}
			if !strings.Contains(e.Error(), c.wantErr) {
				t.Errorf("Error() = %q, want it to contain %q", e.Error(), c.wantErr)
			}
		})
	}
}

func TestRunMissingCommand(t *testing.T) {
	_, err := Run(context.Background(), t.TempDir(), nil, "factory-no-such-command")
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if got := Code(err); got != -1 {
		t.Errorf("Code = %d, want -1 for a command that never ran", got)
	}
}

func TestCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{name: "nil", err: nil, want: 0},
		{name: "other error", err: errors.New("x"), want: 0},
		{name: "sh error", err: &Error{Code: 7}, want: 7},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Code(c.err); got != c.want {
				t.Errorf("Code = %d, want %d", got, c.want)
			}
		})
	}
}

func TestError(t *testing.T) {
	exitErr := errors.New("exit status 1")
	cases := []struct {
		name string
		err  *Error
		want string
	}{
		{
			name: "stderr present",
			err:  &Error{Cmd: "gh pr close 42", Err: exitErr, Stderr: "  permission denied\n"},
			want: "permission denied (gh pr close 42: exit status 1)",
		},
		{
			name: "stderr empty",
			err:  &Error{Cmd: "gh pr close 42", Err: exitErr, Stderr: ""},
			want: "gh pr close 42: exit status 1",
		},
		{
			name: "stderr whitespace only",
			err:  &Error{Cmd: "gh pr close 42", Err: exitErr, Stderr: " \t\n "},
			want: "gh pr close 42: exit status 1",
		},
		{
			name: "stderr over 600 bytes",
			err:  &Error{Cmd: "x", Err: exitErr, Stderr: strings.Repeat("z", 700)},
			want: strings.Repeat("z", 600) + "… (x: exit status 1)",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.err.Error(); got != c.want {
				t.Errorf("Error() = %q, want %q", got, c.want)
			}
		})
	}
}
