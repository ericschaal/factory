package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/github"
)

// rulesGitHub answers DefaultBranch with main and BranchRules with err;
// nothing else is called.
type rulesGitHub struct {
	dispatch.GitHub
	err error
}

func (rulesGitHub) DefaultBranch(context.Context) (string, error) { return "main", nil }

func (g rulesGitHub) BranchRules(context.Context, string) (*github.Rules, error) {
	if g.err != nil {
		return nil, g.err
	}
	return &github.Rules{}, nil
}

func TestLoadRulesWarnsWhenUnreadable(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"read", nil, ""},
		{"unreadable", errors.New("HTTP 404"), "app: could not read branch rules, shown as strict: HTTP 404\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := testRepo(&dispatch.Repo{Name: "app", GH: rulesGitHub{err: c.err}}, &config.Repo{})
			var w strings.Builder
			loadRules(context.Background(), []*dispatch.Repo{r}, &w)
			if w.String() != c.want {
				t.Errorf("warning %q, want %q", w.String(), c.want)
			}
		})
	}
}

func TestPauseResumeCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FACTORY_HOME", home)
	repo := filepath.Join(t.TempDir(), "sample")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := config.AddRepo(repo, "go test ./..."); err != nil {
		t.Fatal(err)
	}

	runCLI := func(args ...string) (stdout, stderr string, exitCode int) {
		t.Helper()
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), testMainEnv+"=1")
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("run %v: %v", args, err)
			}
			exitCode = exitErr.ExitCode()
		}
		return outBuf.String(), errBuf.String(), exitCode
	}

	ctrl := config.DefaultControl()
	const malformed = "{broken"
	if err := os.WriteFile(string(ctrl), []byte(malformed), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, subcmd := range []string{"pause", "resume"} {
		t.Run("malformed/"+subcmd, func(t *testing.T) {
			stdout, stderr, code := runCLI(subcmd)
			if code != 1 {
				t.Errorf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "factory:") || !strings.Contains(stderr, string(ctrl)) || !strings.Contains(stderr, "invalid character") {
				t.Errorf("stderr = %q, want factory control-file error", stderr)
			}
			raw, err := os.ReadFile(string(ctrl))
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != malformed {
				t.Errorf("control file = %q, want untouched %q", string(raw), malformed)
			}
		})
	}

	if err := os.Remove(string(ctrl)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		subcmd     string
		wantStdout string
		wantPaused bool
	}{
		{"pause", "Paused: no new runs. Running agents finish their current bead.\n", true},
		{"resume", "Resumed: new runs start again.\n", false},
	} {
		t.Run("success/"+tc.subcmd, func(t *testing.T) {
			stdout, stderr, code := runCLI(tc.subcmd)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
			}
			if stdout != tc.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tc.wantStdout)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty", stderr)
			}
			c, err := ctrl.Load()
			if err != nil {
				t.Fatal(err)
			}
			if c.Paused != tc.wantPaused {
				t.Errorf("paused = %v, want %v", c.Paused, tc.wantPaused)
			}
		})
	}
}
