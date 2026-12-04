package main

import (
	"context"
	"errors"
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
				return agent.Spec{Dir: "/repo", Model: m, Env: []string{"K=v"}, Confined: true}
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

// Nothing the plan session may run queues a draft: its bd, git and gh
// commands only read, and factory beads apply takes a plan and --schema, no
// more. Queuing lives in factory plan's own process, after the session ends.
func TestOwnerSessionCannotQueueDrafts(t *testing.T) {
	reads := []string{"bd show", "bd list", "bd ready", "bd comments", "git log", "git show", "git diff", "git status",
		"git grep", "git ls-files", "git blame", "git rev-parse", "gh pr list", "gh pr view", "gh pr diff", "factory beads apply --schema"}
	s := dispatch.OwnerSession("/repo", "opus", "/plugin", "/factory:plan-beads", "/home/plans/repo")
	for _, rule := range s.AllowedTools {
		cmd, bash := strings.CutPrefix(rule, "Bash(")
		cmd = strings.TrimSuffix(strings.TrimSuffix(cmd, ")"), ":*")
		switch {
		case !bash && (rule == "Read" || rule == "Grep" || rule == "Glob" || rule == "Edit(//home/plans/repo/**)"):
		case bash && slices.Contains(reads, cmd):
		case bash && cmd == "factory beads apply":
		default:
			t.Errorf("%s: not known to leave drafts alone; show it cannot queue one before allowing it", rule)
		}
	}
	if !slices.Contains(s.DisallowedTools, "Bash(bd comments add:*)") {
		t.Error("bd comments add is allowed")
	}
	var c cli
	k := newParser(&c, context.Background())
	var apply *kong.Node
	for _, n := range k.Model.Children {
		for _, m := range n.Children {
			if n.Name == "beads" && m.Name == "apply" {
				apply = m
			}
		}
	}
	if apply == nil {
		t.Fatal("no beads apply command")
	}
	var flags []string
	for _, f := range apply.Flags {
		flags = append(flags, f.Name)
	}
	if slices.Sort(flags); !slices.Equal(flags, []string{"schema"}) || len(apply.Children) != 0 || len(apply.Positional) != 1 {
		t.Errorf("factory beads apply takes %v, %d subcommands, %d args; a way to queue drafts must not be one of them",
			flags, len(apply.Children), len(apply.Positional))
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
