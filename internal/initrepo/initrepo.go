// Package initrepo onboards a repo: `factory init`. It detects what it can,
// asks only for what it cannot, writes .factory/config.toml, and dry-runs
// the setup and test commands in a fresh worktree.
package initrepo

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/sh"
)

// Detected is what init found.
type Detected struct {
	DefaultBranch  string
	MergeMethods   []string
	RequiredChecks []string
	Setup, Test    string
}

// IO is where init talks to the person.
type IO struct {
	In  io.Reader
	Out io.Writer
}

// Run onboards the repo at dir.
func Run(ctx context.Context, dir string, io IO) error {
	root, err := sh.Run(ctx, dir, nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("not a git checkout: %w", err)
	}
	repo := strings.TrimSpace(string(root))
	gh := &github.Client{Dir: repo}
	say := func(format string, a ...any) { fmt.Fprintf(io.Out, format+"\n", a...) }
	in := bufio.NewReader(io.In)

	d, err := Detect(ctx, repo, gh)
	if err != nil {
		return err
	}
	say("Default branch:  %s", d.DefaultBranch)
	say("Merge methods:   %s (from the branch rules)", strings.Join(d.MergeMethods, ", "))
	say("Required checks: %s", orNone(strings.Join(d.RequiredChecks, ", ")))
	if len(d.MergeMethods) == 0 {
		return errors.New("the default branch accepts no merge method; fix the repo settings or rulesets first")
	}
	if d.Test == "" {
		d.Test = ask(in, io.Out, "Local test command (the full check an agent runs until green)")
		if d.Test == "" {
			return errors.New("a test command is required")
		}
	}
	say("Test command:    %s", d.Test)
	say("Setup command:   %s", orNone(d.Setup))

	if err := writeConfig(repo, d); err != nil {
		return err
	}
	say("Wrote %s", config.RepoConfigPath(repo))
	if err := ignore(repo, ".factory/events.jsonl", ".factory/digests/", ".factory/runs/"); err != nil {
		return err
	}

	if _, err := os.Stat(filepath.Join(repo, ".beads")); errors.Is(err, os.ErrNotExist) {
		say("No .beads/ here: running bd init")
		if out, err := sh.Run(ctx, repo, nil, "bd", "init", "--quiet"); err != nil {
			return fmt.Errorf("bd init: %w\n%s", err, out)
		}
	}
	if added, err := config.AddRepo(repo); err != nil {
		return err
	} else if added {
		say("Registered in %s", config.GlobalPath())
	}

	say("Dry run: setup and test in a fresh worktree of origin/%s…", d.DefaultBranch)
	if err := DryRun(ctx, repo, d, io.Out); err != nil {
		say("Dry run failed: %v", err)
		say("Fix it (or the commands in %s) before the first run.", config.RepoConfigPath(repo))
		return nil
	}
	say("Dry run passed. Start the dispatcher with `factory run`.")
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func ask(in *bufio.Reader, out io.Writer, q string) string {
	fmt.Fprintf(out, "%s: ", q)
	s, _ := in.ReadString('\n')
	return strings.TrimSpace(s)
}

// Detect reads GitHub's branch rules and the repo's files.
func Detect(ctx context.Context, repo string, gh *github.Client) (*Detected, error) {
	d := &Detected{}
	var err error
	if d.DefaultBranch, err = gh.DefaultBranch(ctx); err != nil {
		return nil, fmt.Errorf("gh repo view: %w", err)
	}
	rules, err := gh.BranchRules(ctx, d.DefaultBranch)
	if err != nil {
		return nil, fmt.Errorf("reading branch rules: %w", err)
	}
	d.MergeMethods = rules.MergeMethods
	d.RequiredChecks = rules.RequiredChecks
	if len(d.RequiredChecks) == 0 {
		d.RequiredChecks, _ = gh.RecentCheckNames(ctx)
	}
	d.Test = detectTest(repo)
	d.Setup = detectSetup(repo)
	return d, nil
}

func exists(repo, name string) bool {
	_, err := os.Stat(filepath.Join(repo, name))
	return err == nil
}

func detectTest(repo string) string {
	if b, err := os.ReadFile(filepath.Join(repo, "package.json")); err == nil {
		var p struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(b, &p) == nil && p.Scripts["test"] != "" {
			return packageManager(repo) + " test"
		}
	}
	if b, err := os.ReadFile(filepath.Join(repo, "Makefile")); err == nil {
		if regexp.MustCompile(`(?m)^test:`).Match(b) {
			return "make test"
		}
	}
	switch {
	case exists(repo, "Cargo.toml"):
		return "cargo test"
	case exists(repo, "go.mod"):
		return "go test ./..."
	case exists(repo, "pyproject.toml"):
		return "pytest"
	}
	return ""
}

func packageManager(repo string) string {
	switch {
	case exists(repo, "pnpm-lock.yaml"):
		return "pnpm"
	case exists(repo, "yarn.lock"):
		return "yarn"
	case exists(repo, "bun.lockb"), exists(repo, "bun.lock"):
		return "bun"
	}
	return "npm"
}

func detectSetup(repo string) string {
	switch {
	case exists(repo, "pnpm-lock.yaml"):
		return "pnpm install --frozen-lockfile"
	case exists(repo, "yarn.lock"):
		return "yarn install --frozen-lockfile"
	case exists(repo, "package-lock.json"):
		return "npm ci"
	case exists(repo, "bun.lockb"), exists(repo, "bun.lock"):
		return "bun install"
	case exists(repo, "uv.lock"):
		return "uv sync"
	}
	return ""
}

const configTemplate = `# Factory settings for this repo, written by factory init. Keys are documented
# in config.example.toml in the factory repo.

[repo]
default_branch = %q
# Read from the branch rules by factory init; the dispatcher re-reads them
# if GitHub refuses a merge.
merge_methods = %s
required_checks = %s

[commands]
setup = %q
test = %q

[review]
max_rounds = 3

[models]
backend = "claude"
plan = "claude:claude-opus-5-5"
implement = "claude:claude-opus-5-5"
implement_advanced = "claude:claude-opus-5-5"
# Reviews in a fresh session, even when it also wrote the code.
review = "claude:claude-opus-5-5"
helper = "claude:claude-haiku-5-5"
`

func tomlList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = fmt.Sprintf("%q", x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// writeConfig writes a new config, or refreshes the detected branch facts in
// an existing one and keeps everything else as edited.
func writeConfig(repo string, d *Detected) error {
	p := config.RepoConfigPath(repo)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		body := fmt.Sprintf(configTemplate, d.DefaultBranch, tomlList(d.MergeMethods), tomlList(d.RequiredChecks), d.Setup, d.Test)
		return os.WriteFile(p, []byte(body), 0o644)
	}
	if err != nil {
		return err
	}
	s := string(b)
	s = replaceKey(s, "default_branch", fmt.Sprintf("%q", d.DefaultBranch))
	s = replaceKey(s, "merge_methods", tomlList(d.MergeMethods))
	return os.WriteFile(p, []byte(s), 0o644)
}

func replaceKey(s, key, value string) string {
	re := regexp.MustCompile(`(?m)^` + key + `\s*=.*$`)
	if re.MatchString(s) {
		return re.ReplaceAllString(s, key+" = "+strings.ReplaceAll(value, "$", "$$"))
	}
	return strings.Replace(s, "[repo]\n", "[repo]\n"+key+" = "+value+"\n", 1)
}

// ignore adds lines to .gitignore that are not there yet.
func ignore(repo string, lines ...string) error {
	p := filepath.Join(repo, ".gitignore")
	b, _ := os.ReadFile(p)
	have := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	var add []string
	for _, l := range lines {
		if !have[l] {
			add = append(add, l)
		}
	}
	if len(add) == 0 {
		return nil
	}
	prefix := ""
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		prefix = "\n"
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s\n# factory\n%s\n", prefix, strings.Join(add, "\n"))
	return err
}

// DryRun creates a throwaway worktree of the default branch, runs setup and
// test there, and removes it.
func DryRun(ctx context.Context, repo string, d *Detected, out io.Writer) error {
	g := &gitx.Repo{Dir: repo}
	if err := g.Fetch(ctx); err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	path := filepath.Join(g.WorktreesDir(), "factory-init-check")
	_, _ = sh.Run(ctx, repo, nil, "git", "worktree", "remove", "--force", path)
	if _, err := sh.Run(ctx, repo, nil, "git", "worktree", "add", "--detach", path, "origin/"+d.DefaultBranch); err != nil {
		return err
	}
	defer sh.Run(context.Background(), repo, nil, "git", "worktree", "remove", "--force", path)
	for _, c := range []struct{ name, cmd string }{{"setup", d.Setup}, {"test", d.Test}} {
		if c.cmd == "" {
			continue
		}
		fmt.Fprintf(out, "  %s: %s\n", c.name, c.cmd)
		start := time.Now()
		cmd := exec.CommandContext(ctx, "sh", "-c", c.cmd)
		cmd.Dir = path
		b, err := cmd.CombinedOutput()
		if err != nil {
			tail := string(b)
			if len(tail) > 2000 {
				tail = tail[len(tail)-2000:]
			}
			return fmt.Errorf("%s failed after %s: %v\n%s", c.name, time.Since(start).Round(time.Second), err, tail)
		}
		fmt.Fprintf(out, "  %s passed in %s\n", c.name, time.Since(start).Round(time.Second))
	}
	return nil
}
