package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var wsName = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// WorkspaceName is the normalized name used in Docker volume and image names.
func WorkspaceName(name string) string {
	return strings.Trim(wsName.ReplaceAllString(name, "-"), "-.")
}

// RepoEntry returns the registered repo entry matching path after cleaning.
func (g *Global) RepoEntry(path string) (RepoEntry, bool) {
	want := filepath.Clean(path)
	for _, e := range g.Repos {
		if filepath.Clean(e.Path) == want {
			return e, true
		}
	}
	return RepoEntry{}, false
}

// CheckRepoPath checks a prospective registration against the current
// checkouts. It reports whether the path is already registered.
func (g *Global) CheckRepoPath(path string) (bool, error) {
	if _, ok := g.RepoEntry(path); ok {
		return true, nil
	}
	repos := slices.Clone(g.Repos)
	return false, validateRepoPaths(append(repos, RepoEntry{Path: path}))
}

func validateRepoPaths(repos []RepoEntry) error {
	type namespace struct {
		path, prefix string
	}
	var names []namespace
	resolved := make(map[string]string, len(repos))
	for _, repo := range repos {
		abs, err := filepath.Abs(repo.Path)
		if err != nil {
			return fmt.Errorf("resolve repo %q: %w", repo.Path, err)
		}
		canonical, err := filepath.EvalSymlinks(abs)
		if errors.Is(err, os.ErrNotExist) {
			canonical = abs
		} else if err != nil {
			return fmt.Errorf("resolve repo %q: %w", repo.Path, err)
		}
		if other, ok := resolved[canonical]; ok {
			return fmt.Errorf("registered repos %q and %q refer to the same checkout", other, repo.Path)
		}
		resolved[canonical] = repo.Path
		name := strings.ToLower(WorkspaceName(filepath.Base(repo.Path)))
		if name == "" {
			return fmt.Errorf("registered repo %q has no usable workspace name", repo.Path)
		}
		prefix := name + "."
		for _, other := range names {
			if strings.HasPrefix(prefix, other.prefix) || strings.HasPrefix(other.prefix, prefix) {
				return fmt.Errorf("registered repos %q and %q have overlapping Factory namespaces; rename one checkout and update its registration", other.path, repo.Path)
			}
		}
		names = append(names, namespace{path: repo.Path, prefix: prefix})
	}
	return nil
}
