package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRepoPaths(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "real")
	if err := os.Mkdir(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(checkout, alias); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		first, second string
		conflict      bool
	}{
		"different":             {"a/alpha", "b/beta", false},
		"same basename":         {"a/alpha", "b/alpha", true},
		"same lowercase image":  {"a/Alpha", "b/alpha", true},
		"normalized name":       {"a/alpha beta", "b/alpha-beta", true},
		"dotted prefix overlap": {"a/alpha", "b/alpha.beta", true},
		"checkout alias":        {"real", "alias", true},
	} {
		t.Run(name, func(t *testing.T) {
			first, second := filepath.Join(root, c.first), filepath.Join(root, c.second)
			err := validateRepoPaths([]RepoEntry{{Path: first}, {Path: second}})
			if (err != nil) != c.conflict {
				t.Fatalf("ValidateRepoPaths = %v; conflict=%t", err, c.conflict)
			}
			if err != nil && (!strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), second)) {
				t.Errorf("error does not identify both checkouts: %v", err)
			}
		})
	}
}

func TestAddRepoRejectsNamespaceConflict(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	root := t.TempDir()
	first := filepath.Join(root, "one", "app")
	other := filepath.Join(root, "two", "app")
	if added, err := AddRepo(first, "go test ./..."); !added || err != nil {
		t.Fatalf("register first checkout = %v, %v", added, err)
	}
	if added, err := AddRepo(other, "go test ./..."); added || err == nil {
		t.Fatalf("register colliding checkout = %v, %v; want a collision", added, err)
	}
	g, err := LoadGlobal()
	if err != nil || len(g.Repos) != 1 || g.Repos[0].Path != first {
		t.Fatalf("config after rejected registration = %#v, %v", g, err)
	}
}

func TestRepoEntry(t *testing.T) {
	g := &Global{
		Repos: []RepoEntry{
			{Path: "/src/app", Test: "make check"},
			{Path: "/src/cleaned/", Test: "go test ./..."},
			{Path: "/src/notest"},
		},
	}
	for _, c := range []struct {
		name string
		path string
		want RepoEntry
		ok   bool
	}{
		{
			name: "exact match",
			path: "/src/app",
			want: RepoEntry{Path: "/src/app", Test: "make check"},
			ok:   true,
		},
		{
			name: "trailing slash on query",
			path: "/src/app/",
			want: RepoEntry{Path: "/src/app", Test: "make check"},
			ok:   true,
		},
		{
			name: "trailing slash on entry",
			path: "/src/cleaned",
			want: RepoEntry{Path: "/src/cleaned/", Test: "go test ./..."},
			ok:   true,
		},
		{
			name: "entry with no test command",
			path: "/src/notest",
			want: RepoEntry{Path: "/src/notest"},
			ok:   true,
		},
		{
			name: "not registered",
			path: "/src/other",
			want: RepoEntry{},
			ok:   false,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := g.RepoEntry(c.path)
			if ok != c.ok || got != c.want {
				t.Errorf("RepoEntry(%q) = (%+v, %t), want (%+v, %t)", c.path, got, ok, c.want, c.ok)
			}
		})
	}
}
