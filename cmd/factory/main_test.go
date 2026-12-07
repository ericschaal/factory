package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/github"
)

func TestParseFreeText(t *testing.T) {
	tests := []struct {
		args []string
		want func(c cli) bool
	}{
		{[]string{"answer", "x", "- use option A"}, func(c cli) bool { return c.Answer.ID == "x" && c.Answer.Text == "- use option A" }},
		{[]string{"answer", "x", "--cap is 3"}, func(c cli) bool { return c.Answer.Text == "--cap is 3" }},
		{[]string{"answer", "x", "--", "plain"}, func(c cli) bool { return c.Answer.Text == "plain" }},
		{[]string{"answer", "x", "--", "--help"}, func(c cli) bool { return c.Answer.Text == "--help" }},
		{[]string{"answer", "x", "--help is not what I need"}, func(c cli) bool {
			return c.Answer.Text == "--help is not what I need"
		}},
		{[]string{"plan", "fix", "the", "--cap", "parsing"}, func(c cli) bool {
			return len(c.Plan.Goal) == 4 && c.Plan.Goal[2] == "--cap"
		}},
		{[]string{"cap", "3"}, func(c cli) bool { return c.Cap.N == 3 }},
		{[]string{"hook", "pretool"}, func(c cli) bool { return true }},
		{[]string{"drop", "x"}, func(c cli) bool { return c.Drop.ID == "x" }},
		{[]string{"doctor", "--colima-yaml"}, func(c cli) bool { return c.Doctor.ColimaYAML }},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			var c cli
			if _, err := parse(newParser(&c, context.Background()), tt.args); err != nil {
				t.Errorf("%q: %v", tt.args, err)
			} else if !tt.want(c) {
				t.Errorf("%q: parsed to %+v", tt.args, c)
			}
		})
	}
	for _, flag := range []string{"--help", "-h"} {
		args := []string{"answer", "x", flag}
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var c cli
			var out strings.Builder
			type exited struct{ code int }
			k := newParser(&c, context.Background(),
				kong.Writers(&out, &out),
				kong.Exit(func(code int) { panic(exited{code}) }))
			defer func() {
				e, ok := recover().(exited)
				if !ok || e.code != 0 {
					t.Errorf("%q: want help and exit 0, got %+v", args, e)
				}
				if c.Answer.Text != "" {
					t.Errorf("%q: answer text set to %q", args, c.Answer.Text)
				}
				if !strings.Contains(out.String(), "factory answer") {
					t.Errorf("%q: printed %q, want answer's usage", args, out.String())
				}
			}()
			_, _ = parse(k, args)
		})
	}
}

func TestUsageErrorExits2OnStderr(t *testing.T) {
	tests := map[string][]string{
		"missing argument": {"cap"},
		"unknown flag":     {"status", "--nope"},
		"unknown command":  {"nope"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			var c cli
			var stdout, stderr strings.Builder
			type exited struct{ code int }
			k := newParser(&c, context.Background(),
				kong.Writers(&stdout, &stderr),
				kong.Exit(func(code int) { panic(exited{code}) }))
			defer func() {
				if e, ok := recover().(exited); !ok || e.code != 2 {
					t.Errorf("%q: want exit 2, got %+v", args, e)
				}
				if stdout.Len() != 0 {
					t.Errorf("%q: stdout %q, want nothing", args, stdout.String())
				}
				if got := stderr.String(); !strings.Contains(got, "Usage: factory") || !strings.Contains(got, "factory: error:") {
					t.Errorf("%q: stderr %q, want the usage and the error", args, got)
				}
			}()
			_, err := parse(k, args)
			exitOnParseError(k, err)
		})
	}
}

func TestPlanPromptAlwaysStartsTheSkill(t *testing.T) {
	if got := planPrompt(""); got != "" {
		t.Errorf("no goal: %q", got)
	}
	if got := planPrompt("clean the tests"); got != "plan clean the tests" {
		t.Errorf("goal: %q", got)
	}
}

func TestLogRejectsNegativeN(t *testing.T) {
	err := (logCmd{N: -1}).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "-n") {
		t.Fatalf("logCmd{N: -1}.Run = %v, want an error naming -n", err)
	}
}

func TestCwdRepoReportsAMissingWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PWD", "")
	if _, err := os.Getwd(); err == nil {
		t.Skip("os.Getwd succeeds in a deleted directory on this platform")
	}
	_, _, err := cwdRepo(context.Background())
	if err == nil || strings.Contains(err.Error(), "not in a git checkout") {
		t.Fatalf("cwdRepo in a deleted directory = %v, want the os.Getwd error", err)
	}
}

// factory plan starts models.plan's provider's interactive session with
// the provider's own model id, and says in one line when there is none.
func TestOwnerCommand(t *testing.T) {
	backends := map[string]agent.Backend{"claude": &agent.Claude{Bin: "/bin/sh"}, "agy": &agent.Agy{}}
	for _, c := range []struct{ name, id, model, err string }{
		{"claude", "claude:claude-opus-5-5", "claude-opus-5-5", ""},
		{"agy has no interactive session", "agy:gemini-4-neon", "", "agy has no interactive session"},
		{"no backend", "codex:gpt-5", "", `no "codex" provider`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var model string
			cmd, err := ownerCommand(backends, c.id, func(m string) agent.Spec {
				model = m
				return agent.Spec{Dir: "/repo", Model: m, Env: []string{"K=v"}, Sandbox: &agent.Sandbox{}}
			})
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) || strings.Contains(err.Error(), "\n") {
					t.Fatalf("ownerCommand(%q) = %v; want one line saying %q", c.id, err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if model != c.model || !slices.Contains(cmd.Args, c.model) {
				t.Errorf("session for model %q, args %q; want %q", model, cmd.Args, c.model)
			}
			if cmd.Dir != "/repo" || !slices.Contains(cmd.Env, "K=v") {
				t.Errorf("dir %q, env has K=v: %t; want the spec's", cmd.Dir, slices.Contains(cmd.Env, "K=v"))
			}
		})
	}
}

func TestFindRepo(t *testing.T) {
	a := &dispatch.Repo{Name: "a", Path: "/src/a"}
	b := &dispatch.Repo{Name: "b", Path: "/src/b"}
	c := &dispatch.Repo{Name: "c", Path: "/src/c"}
	repos := []*dispatch.Repo{a, b, c}
	errLocked := errors.New("database is locked")
	errGone := errors.New("bd: executable file not found")
	tests := []struct {
		name   string
		wd     string
		has    []*dispatch.Repo
		failed map[*dispatch.Repo]error // repos whose lookup errs
		want   *dispatch.Repo
		err    string
	}{
		{"cwd repo has the bead", "/src/a/sub", []*dispatch.Repo{a, b}, nil, a, ""},
		{"cwd repo lacks it, another has it", "/src/a", []*dispatch.Repo{b}, nil, b, ""},
		{"no repo has it", "/src/a", nil, nil, nil, "no registered repo has bead B-123"},
		{"cwd outside every repo", "/elsewhere", []*dispatch.Repo{c}, nil, c, ""},
		{"sibling directory sharing a prefix is outside", "/src/a..x", []*dispatch.Repo{a, b}, nil, nil, "a, b"},
		{"subdirectory named like .. is inside", "/src/a/..x", []*dispatch.Repo{a, b}, nil, a, ""},
		{"two other repos have it", "/elsewhere", []*dispatch.Repo{a, b}, nil, nil, "a, b"},
		{"cwd repo's bd fails, no other has it", "/src/a", nil, map[*dispatch.Repo]error{a: errLocked}, nil, "repo a: database is locked"},
		{"first failure wins", "/src/b", nil, map[*dispatch.Repo]error{a: errGone, b: errLocked}, nil, "repo b: database is locked"},
		{"cwd repo's bd fails, another has it", "/src/a", []*dispatch.Repo{b}, map[*dispatch.Repo]error{a: errLocked}, b, ""},
		{"another repo's bd fails, cwd repo has it", "/src/a", []*dispatch.Repo{a}, map[*dispatch.Repo]error{b: errLocked}, a, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := findRepo(tt.wd, repos, "B-123", func(r *dispatch.Repo) (bool, error) {
				if err := tt.failed[r]; err != nil {
					return false, err
				}
				return slices.Contains(tt.has, r), nil
			})
			if got != tt.want {
				t.Errorf("findRepo = %v, want %v", got, tt.want)
			}
			if (err != nil) != (tt.err != "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("findRepo error = %v, want one containing %q", err, tt.err)
			}
		})
	}
}

// A SIGTERM sent to factory plan reaches its Claude child, and runOwner
// returns once the child has ended.
func TestRunOwnerForwardsSIGTERM(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	ready, got := filepath.Join(dir, "ready"), filepath.Join(dir, "got")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // a child that never gets ready
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", `trap 'echo term > "$1"; exit 0' TERM; touch "$2"; while :; do sleep 0.1; done`, "sh", got, ready)
	go func() {
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(ready); err == nil {
				// The child is running, so runOwner catches SIGTERM by now.
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	terminated, err := runOwner(cmd)
	if err != nil || !terminated {
		t.Fatalf("runOwner = %v, %v; want true, nil", terminated, err)
	}
	if b, err := os.ReadFile(got); err != nil || strings.TrimSpace(string(b)) != "term" {
		t.Errorf("the child did not get SIGTERM: %q, %v", b, err)
	}
}

// rulesGitHub answers BranchRules with err; nothing else is called.
type rulesGitHub struct {
	dispatch.GitHub
	err error
}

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
			r := &dispatch.Repo{Name: "app", Cfg: &config.Repo{}, GH: rulesGitHub{err: c.err}}
			var w strings.Builder
			loadRules(context.Background(), []*dispatch.Repo{r}, &w)
			if w.String() != c.want {
				t.Errorf("warning %q, want %q", w.String(), c.want)
			}
		})
	}
}

// recordingBackend has an interactive session that records its spec.
type recordingBackend struct {
	agent.Backend
	spec agent.Spec
}

func (b *recordingBackend) Interactive(s agent.Spec) (*exec.Cmd, error) {
	b.spec = s
	cmd := exec.Command("true")
	cmd.Dir = s.Dir
	return cmd, nil
}

// factory plan runs the planner in a clone of origin's default branch as
// fetched when it starts, not in the lead's checkout, which it leaves as it
// was; its door still reads the lead's repo, and the clone goes when the
// session ends, whether it ran or not.
func TestPlanSessionRunsInAFreshCloneOfOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(dir, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		git(dir, "add", "f")
		git(dir, "commit", "-q", "-m", content)
	}
	tmp := t.TempDir()
	origin, lead, other := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "app"), filepath.Join(tmp, "other")
	git(tmp, "init", "-q", "--bare", "-b", "main", origin)
	git(tmp, "clone", "-q", origin, lead)
	git(lead, "checkout", "-q", "-b", "main")
	commit(lead, "old")
	git(lead, "push", "-q", "origin", "main")
	git(tmp, "clone", "-q", origin, other)
	commit(other, "new")
	git(other, "push", "-q", "origin", "main")
	// The lead is behind origin, on a branch of their own, with an edit.
	git(lead, "checkout", "-q", "-b", "mine")
	if err := os.WriteFile(filepath.Join(lead, "f"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := git(lead, "show-ref", "--heads") + "\n" + git(lead, "rev-parse", "HEAD") + "\n" + git(lead, "status", "--porcelain")

	cfg := &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:m"}}}
	cfg.Repo.DefaultBranch = "main"
	r := dispatch.NewRepo(lead, cfg)
	be := &recordingBackend{}
	backends := map[string]agent.Backend{"claude": be}
	var during string
	err := planSession(context.Background(), r, backends, "/plugin", "/bin/factory", "a goal", func(cmd *exec.Cmd) (bool, error) {
		b, err := os.ReadFile(filepath.Join(cmd.Dir, "f"))
		if err != nil {
			return false, err
		}
		during = string(b)
		return false, cmd.Run()
	})
	if err != nil {
		t.Fatal(err)
	}
	clone := be.spec.Dir
	if clone == "" || clone == lead || during != "new" {
		t.Errorf("session in %q reading f = %q; want a clone of origin's main reading %q", clone, during, "new")
	}
	if want := []string{"/bin/factory", "mcp", "--repo", lead}; !slices.Equal(be.spec.MCP["factory"], want) {
		t.Errorf("door %q, want %q", be.spec.MCP["factory"], want)
	}
	if _, err := os.Stat(clone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("clone %s left after the session: %v", clone, err)
	}
	after := git(lead, "show-ref", "--heads") + "\n" + git(lead, "rev-parse", "HEAD") + "\n" + git(lead, "status", "--porcelain")
	if after != before {
		t.Errorf("lead's checkout went from\n%s\nto\n%s", before, after)
	}

	t.Run("removed when the session does not start", func(t *testing.T) {
		be := &recordingBackend{}
		err := planSession(context.Background(), r, map[string]agent.Backend{"claude": be}, "/plugin", "/bin/factory", "", func(*exec.Cmd) (bool, error) {
			return false, errors.New("no terminal")
		})
		if err == nil || be.spec.Dir == "" {
			t.Fatalf("planSession = %v in %q; want an error after the clone was made", err, be.spec.Dir)
		}
		if _, err := os.Stat(be.spec.Dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("clone %s left after a failed session: %v", be.spec.Dir, err)
		}
	})

	// Claude Code asks the lead to trust each new folder, so every session
	// is in the one they trusted the first time.
	t.Run("the same folder every session", func(t *testing.T) {
		be := &recordingBackend{}
		err := planSession(context.Background(), r, map[string]agent.Backend{"claude": be}, "/plugin", "/bin/factory", "", func(cmd *exec.Cmd) (bool, error) {
			return false, cmd.Run()
		})
		if err != nil {
			t.Fatal(err)
		}
		if be.spec.Dir != clone {
			t.Errorf("second session in %s, want the first's %s", be.spec.Dir, clone)
		}
	})

	t.Run("refused while another session runs", func(t *testing.T) {
		var second error
		err := planSession(context.Background(), r, map[string]agent.Backend{"claude": &recordingBackend{}}, "/plugin", "/bin/factory", "", func(cmd *exec.Cmd) (bool, error) {
			second = planSession(context.Background(), r, map[string]agent.Backend{"claude": &recordingBackend{}}, "/plugin", "/bin/factory", "", func(*exec.Cmd) (bool, error) {
				return false, errors.New("a second session ran")
			})
			if _, err := os.Stat(filepath.Join(cmd.Dir, "f")); err != nil {
				return false, fmt.Errorf("the second session touched the first's clone: %w", err)
			}
			return false, cmd.Run()
		})
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(second, dispatch.ErrPlanRunning) {
			t.Errorf("second session = %v, want %v", second, dispatch.ErrPlanRunning)
		}
	})
}
