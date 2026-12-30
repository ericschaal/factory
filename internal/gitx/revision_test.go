package gitx

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestShowAndTouched(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir := newRepo(t)
	if err := os.MkdirAll(filepath.Join(dir, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	from := commit(t, dir, "start", map[string]string{"AGENTS.md": "rules\n", ".github/ci.yml": "on: push\n"})
	run(t, dir, "mv", ".github/ci.yml", "ci.yml")
	run(t, dir, "commit", "--quiet", "-m", "move")
	to := run(t, dir, "rev-parse", "HEAD")
	r := &Repo{Dir: dir}
	if got, ok, err := r.Show(ctx, from, "AGENTS.md"); err != nil || !ok || got != "rules\n" {
		t.Errorf("Show AGENTS.md = %q, %v, %v", got, ok, err)
	}
	if got, ok, err := r.Show(ctx, from, "NOPE.md"); err != nil || ok || got != "" {
		t.Errorf("Show of a missing file = %q, %v, %v", got, ok, err)
	}
	for path, want := range map[string]bool{".github": true, ".github/ci.yml": true, "ci.yml": false, "/etc/passwd": false, "": false, "../x": false} {
		if got, err := r.PathExists(ctx, from, path); err != nil || got != want {
			t.Errorf("PathExists(%q) = %v, %v; want %v, nil", path, got, err, want)
		}
	}
	if _, found, err := r.Show(ctx, "missing-revision", "AGENTS.md"); err == nil || found {
		t.Errorf("Show at a missing revision = %v, %v; want false and an error", found, err)
	}
	got, err := r.Touched(ctx, from, to)
	if err != nil || !slices.Equal(got, []string{".github/ci.yml", "ci.yml"}) {
		t.Errorf("Touched = %v, %v; want both sides of the rename", got, err)
	}
}

// Touched names files as they are, whatever bytes they hold: a quoted name
// would not start with its folder.
func TestTouchedNames(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	for name, file := range map[string]string{
		"plain":     ".github/workflows/ci.yml",
		"non-ascii": ".github/workflows/dé.yml",
		"quote":     ".github/workflows/a\"b.yml",
		"newline":   ".github/workflows/a\nb.yml",
		"tab":       ".github/workflows/a\tb.yml",
		"space":     ".github/workflows/a b.yml",
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			from := commit(t, dir, "start", map[string]string{"README": "x\n"})
			if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
				t.Fatal(err)
			}
			to := commit(t, dir, "add", map[string]string{file: "on: push\n"})
			got, err := (&Repo{Dir: dir}).Touched(ctx, from, to)
			if err != nil || !slices.Equal(got, []string{file}) {
				t.Errorf("Touched = %q, %v; want %q", got, err, file)
			}
		})
	}
}

func TestArchive(t *testing.T) {
	needGit(t)
	dir := newRepo(t)
	sha := commit(t, dir, "start", map[string]string{"a.txt": "a\n"})
	commit(t, dir, "later", map[string]string{"b.txt": "b\n"})
	out := t.TempDir()
	if err := (&Repo{Dir: dir}).Archive(context.Background(), sha, out); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(out)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"a.txt"}) {
		t.Errorf("archive holds %v, want [a.txt]", names)
	}
}
