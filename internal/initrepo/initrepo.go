// Package initrepo onboards a repo: `factory init`. It reads what GitHub
// says of the repo, detects or asks for its test command, registers both in
// the factory's config, and dry-runs the test command in a fresh worktree.
package initrepo

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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
	Test           string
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
	say("Required checks: %s", orEvery(strings.Join(d.RequiredChecks, ", ")))
	if len(d.MergeMethods) == 0 {
		return errors.New("the default branch accepts no merge method; fix the repo settings or rulesets first")
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	if _, err := g.CheckRepoPath(repo); err != nil {
		return err
	}
	registered := false
	for _, e := range g.Repos {
		if filepath.Clean(e.Path) == filepath.Clean(repo) && e.Test != "" {
			d.Test, registered = e.Test, true
		}
	}
	if d.Test == "" {
		d.Test = ask(in, io.Out, "Local test command (the full check an agent runs until green)")
		if d.Test == "" {
			return errors.New("a test command is required")
		}
	}
	say("Test command:    %s", d.Test)

	if err := ignore(repo, ".factory/events.jsonl", ".factory/mergeline.json*", ".factory/digests/", ".factory/runs/"); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(repo, ".beads")); errors.Is(err, os.ErrNotExist) {
		say("No .beads/ here: running bd init")
		if out, err := sh.Run(ctx, repo, nil, "bd", "init", "--quiet"); err != nil {
			return fmt.Errorf("bd init: %w\n%s", err, out)
		}
	}
	if registered {
		say("Already registered in %s; edit its entry there to change it", config.GlobalPath())
	} else if added, err := config.AddRepo(repo, d.Test); err != nil {
		return err
	} else if added {
		say("Registered in %s; edit its entry there to change the test command", config.GlobalPath())
	} else {
		say("Registered in %s with no test command: add test = %q to its [[repo]] entry", config.GlobalPath(), d.Test)
	}

	say("Dry run: the test command in a fresh worktree of origin/%s…", d.DefaultBranch)
	if err := DryRun(ctx, repo, d, io.Out); err != nil {
		say("Dry run failed: %v", err)
		say("Fix it (or the test command in %s) before the first run.", config.GlobalPath())
		return nil
	}
	say("Dry run passed. Start the dispatcher with `factory run`.")
	return nil
}

func orEvery(s string) string {
	if s == "" {
		return "none: every check on a PR must pass"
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
	d.Test = detectTest(repo)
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
	_, err = fmt.Fprintf(f, "%s\n# factory\n%s\n", prefix, strings.Join(add, "\n"))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// DryRun creates a throwaway worktree of the default branch, runs the test
// command there, and removes it.
func DryRun(ctx context.Context, repo string, d *Detected, out io.Writer) error {
	g := &gitx.Repo{Dir: repo}
	if err := g.Fetch(ctx); err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	path := filepath.Join(g.WorktreesDir(), "factory-init-check")
	if err := g.CheckoutDetached(ctx, path, "origin/"+d.DefaultBranch); err != nil {
		return err
	}
	defer os.RemoveAll(path)
	fmt.Fprintf(out, "  test: %s\n", d.Test)
	start := time.Now()
	cmd := sh.Command(ctx, "sh", "-c", d.Test)
	cmd.Dir = path
	b, err := cmd.CombinedOutput()
	if err != nil {
		tail := string(b)
		if len(tail) > 2000 {
			tail = tail[len(tail)-2000:]
		}
		return fmt.Errorf("test failed after %s: %w\n%s", time.Since(start).Round(time.Second), err, tail)
	}
	fmt.Fprintf(out, "  test passed in %s\n", time.Since(start).Round(time.Second))
	return nil
}
