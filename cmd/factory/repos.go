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

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/plugin"
)

// load reads the global config and every registered repo. withPlugin
// materializes each repo's plugin (only the dispatcher needs it).
func load(withPlugin bool) (*config.Global, []*dispatch.Repo, error) {
	g, err := config.LoadGlobal()
	if err != nil {
		return nil, nil, err
	}
	var repos []*dispatch.Repo
	for _, e := range g.Repos {
		cfg, err := g.Repo(e.Path)
		if err != nil {
			return nil, nil, err
		}
		r := dispatch.NewRepo(e.Path, cfg)
		r.Mirror = filepath.Join(g.Containers.Mirrors, r.Name)
		if withPlugin {
			if r.PluginDir, err = plugin.Materialize(r.Name, e.Path); err != nil {
				return nil, nil, err
			}
		}
		repos = append(repos, r)
	}
	if len(repos) == 0 {
		return nil, nil, fmt.Errorf("no repos registered: run `factory init` in a repo")
	}
	return g, repos, nil
}

// repoFor finds the registered repo whose bd knows bead, trying the current
// directory's repo first.
func repoFor(ctx context.Context, repos []*dispatch.Repo, bead string) (*dispatch.Repo, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	r, err := findRepo(wd, repos, sought{"bead", bead, ""}, func(r *dispatch.Repo) (bool, error) {
		_, err := r.BD.Show(ctx, bead)
		if errors.Is(err, beads.ErrNotFound) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return r, err
}

// sought is what findRepo looks for, to name it in its errors: a kind of
// thing with its id, and what in a repo holds it when not the repo itself.
type sought struct{ kind, id, in string }

func (s sought) String() string { return s.kind + " " + s.id }

// findRepo picks the repo that has what: the one containing wd if it does,
// else the only other one that does. has errs when it cannot tell; with no
// match, the first such error is returned, as the likelier cause.
func findRepo(wd string, repos []*dispatch.Repo, what sought, has func(*dispatch.Repo) (bool, error)) (*dispatch.Repo, error) {
	var lookupErr error
	check := func(r *dispatch.Repo) bool {
		ok, err := has(r)
		if err != nil && lookupErr == nil {
			lookupErr = fmt.Errorf("looking for %s in repo %s: %w", what, r.Name, err)
		}
		return err == nil && ok
	}
	var here *dispatch.Repo
	for _, r := range repos {
		if contains(r, wd) {
			here = r
			break
		}
	}
	if here != nil && check(here) {
		return here, nil
	}
	var found []*dispatch.Repo
	for _, r := range repos {
		if r != here && check(r) {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		if lookupErr != nil {
			return nil, lookupErr
		}
		return nil, fmt.Errorf("no registered repo%s has %s", what.in, what)
	case 1:
		return found[0], nil
	}
	var names []string
	for _, r := range found {
		names = append(names, r.Name)
	}
	return nil, fmt.Errorf("%s is in several registered repos (%s); run it inside the one you mean", what, strings.Join(names, ", "))
}

// contains reports whether path is r's directory or inside it.
func contains(r *dispatch.Repo, path string) bool {
	rel, err := filepath.Rel(r.Path, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// auditRepo is the registered repo `factory audit` asks for: the one called
// name, or with name "" the innermost one you are in. A name two checkouts
// share is refused: run it inside the one you mean.
func auditRepo(name string) (*dispatch.Repo, error) {
	_, repos, err := load(false)
	if err != nil {
		return nil, err
	}
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return pickRepo(repos, name, wd)
}

// pickRepo is auditRepo on repos, from wd.
func pickRepo(repos []*dispatch.Repo, name, wd string) (*dispatch.Repo, error) {
	var found []*dispatch.Repo
	for _, r := range repos {
		if name == r.Name || name == "" && contains(r, wd) {
			found = append(found, r)
		}
	}
	switch {
	case len(found) == 0:
		return nil, fmt.Errorf("no registered repo %q; run it inside one or name it", name)
	case len(found) > 1 && name != "":
		var paths []string
		for _, r := range found {
			paths = append(paths, r.Path)
		}
		return nil, fmt.Errorf("%d registered repos are called %q (%s); run it inside the one you mean", len(found), name, strings.Join(paths, ", "))
	}
	// Checkouts that contain wd are nested: the innermost has the longest path.
	return slices.MaxFunc(found, func(a, b *dispatch.Repo) int {
		return len(filepath.Clean(a.Path)) - len(filepath.Clean(b.Path))
	}), nil
}

// cwdRepo is the registered repo of the current directory, with what
// GitHub says of it.
func cwdRepo(ctx context.Context) (*dispatch.Repo, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil, fmt.Errorf("not in a git checkout")
	}
	return repoAt(ctx, strings.TrimSpace(string(out)))
}

// repoAt is the registered repo at path, with what GitHub says of it.
func repoAt(ctx context.Context, path string) (*dispatch.Repo, error) {
	g, err := config.LoadGlobal()
	if err != nil {
		return nil, err
	}
	cfg, err := g.Repo(path)
	if err != nil {
		return nil, err
	}
	r := dispatch.NewRepo(path, cfg)
	if err := r.LoadRules(ctx); err != nil {
		return nil, fmt.Errorf("reading %s's default branch and its rules from GitHub: %w", r.Name, err)
	}
	return r, nil
}
