package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hostWithOrigin is a repo with a bare origin, branches main and feature on
// it, fetched.
func hostWithOrigin(t *testing.T) (host, origin string) {
	t.Helper()
	host = newRepo(t)
	commit(t, host, "start", map[string]string{"a.txt": "a\n"})
	origin = filepath.Join(t.TempDir(), "origin.git")
	run(t, host, "init", "--quiet", "--bare", origin)
	run(t, host, "remote", "add", "origin", origin)
	run(t, host, "push", "--quiet", "origin", "main")
	run(t, host, "checkout", "--quiet", "-b", "feature")
	commit(t, host, "feature", map[string]string{"f.txt": "f\n"})
	run(t, host, "push", "--quiet", "origin", "feature")
	run(t, host, "checkout", "--quiet", "main")
	run(t, host, "fetch", "--quiet", "origin")
	return host, origin
}

func refs(t *testing.T, dir string) []string {
	t.Helper()
	out := run(t, dir, "for-each-ref", "--format=%(refname)")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func TestSyncMirror(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	host, _ := hostWithOrigin(t)
	r := &Repo{Dir: host}
	mirror := filepath.Join(t.TempDir(), "mirrors", "repo")
	if err := r.SyncMirror(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	if got, want := refs(t, mirror), []string{"refs/heads/feature", "refs/heads/main"}; !slices.Equal(got, want) {
		t.Errorf("mirror refs %v, want %v", got, want)
	}
	if got, want := run(t, mirror, "rev-parse", "refs/heads/feature"), run(t, host, "rev-parse", "origin/feature"); got != want {
		t.Errorf("mirror feature at %s, want %s", got, want)
	}

	// A head staged for a review shows up as a branch; a branch deleted on
	// origin, and an unstaged review head, are pruned.
	head := run(t, host, "rev-parse", "origin/feature")
	if err := r.UpdateRef(ctx, MirrorReviewRefs+"b-1", head); err != nil {
		t.Fatal(err)
	}
	run(t, host, "push", "--quiet", "origin", "--delete", "feature")
	run(t, host, "fetch", "--quiet", "--prune", "origin")
	if err := r.SyncMirror(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	if got, want := refs(t, mirror), []string{"refs/heads/" + ReviewBranch("b-1"), "refs/heads/main"}; !slices.Equal(got, want) {
		t.Errorf("mirror refs %v, want %v", got, want)
	}
	if err := r.DeleteRef(ctx, MirrorReviewRefs+"b-1"); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteRef(ctx, MirrorReviewRefs+"b-1"); err != nil {
		t.Errorf("deleting a ref twice: %v", err)
	}
	if err := r.SyncMirror(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	if got := refs(t, mirror); !slices.Equal(got, []string{"refs/heads/main"}) {
		t.Errorf("mirror refs %v, want only main", got)
	}
	if err := r.SyncMirror(ctx, "rel/mirror"); err == nil {
		t.Error("a relative mirror path was taken")
	}
}

func TestPushRef(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	host, origin := hostWithOrigin(t)
	r := &Repo{Dir: host}
	base := run(t, host, "rev-parse", "origin/main")
	run(t, host, "checkout", "--quiet", "-b", "work")
	next := commit(t, host, "work", map[string]string{"w.txt": "w\n"})
	run(t, host, "checkout", "--quiet", "main")
	if err := r.UpdateRef(ctx, "refs/factory/b-1", next); err != nil {
		t.Fatal(err)
	}
	if err := r.PushRef(ctx, "refs/factory/b-1", "bead/b-1"); err != nil {
		t.Fatal(err)
	}
	if got := run(t, origin, "rev-parse", "refs/heads/bead/b-1"); got != next {
		t.Errorf("origin bead/b-1 at %s, want %s", got, next)
	}
	// Never forced: a ref behind the branch is refused.
	if err := r.UpdateRef(ctx, "refs/factory/b-1", base); err != nil {
		t.Fatal(err)
	}
	if err := r.PushRef(ctx, "refs/factory/b-1", "bead/b-1"); !errors.Is(err, ErrNonFastForward) {
		t.Errorf("push that rewinds the branch: %v, want ErrNonFastForward", err)
	}
	run(t, host, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	if err := r.PushRef(ctx, "refs/factory/b-1", "bead/b-1"); err == nil || errors.Is(err, ErrNonFastForward) {
		t.Errorf("push to an unreachable repo: %v, want a transport error", err)
	}
}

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

func TestIdentity(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir := newRepo(t)
	if n, e := (&Repo{Dir: dir}).Identity(ctx); n != "Test" || e != "test@example.com" {
		t.Errorf("Identity = %s <%s>", n, e)
	}
	bare := filepath.Join(t.TempDir(), "bare")
	run(t, filepath.Dir(bare), "init", "--quiet", "--bare", bare)
	if n, e := (&Repo{Dir: bare}).Identity(ctx); n != "factory" || e != "factory@localhost" {
		t.Errorf("Identity without config = %s <%s>", n, e)
	}
}

func TestSyncMirrorObjectFormat(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			host := filepath.Join(t.TempDir(), "repo")
			run(t, t.TempDir(), "init", "--quiet", "-b", "main", "--object-format="+format, host)
			configure(t, host)
			commit(t, host, "start", map[string]string{"a.txt": "a\n"})
			origin := filepath.Join(t.TempDir(), "origin.git")
			run(t, host, "init", "--quiet", "--bare", "--object-format="+format, origin)
			run(t, host, "remote", "add", "origin", origin)
			run(t, host, "push", "--quiet", "origin", "main")
			run(t, host, "fetch", "--quiet", "origin")
			r := &Repo{Dir: host}

			// A mirror left with the other format is made again.
			other := map[string]string{"sha1": "sha256", "sha256": "sha1"}[format]
			mirror := filepath.Join(t.TempDir(), "mirrors", "repo")
			run(t, t.TempDir(), "init", "--quiet", "--bare", "--object-format="+other, mirror)
			if err := r.SyncMirror(ctx, mirror); err != nil {
				t.Fatal(err)
			}
			if got := run(t, mirror, "rev-parse", "--show-object-format"); got != format {
				t.Errorf("mirror object format %s, want %s", got, format)
			}
			if got, want := run(t, mirror, "rev-parse", "refs/heads/main"), run(t, host, "rev-parse", "origin/main"); got != want {
				t.Errorf("mirror main at %s, want %s", got, want)
			}
			// A mirror of the right format is kept.
			run(t, mirror, "config", "factory.kept", "yes")
			if err := r.SyncMirror(ctx, mirror); err != nil {
				t.Fatal(err)
			}
			if got := run(t, mirror, "config", "factory.kept"); got != "yes" {
				t.Errorf("a mirror of the right format was made again")
			}
		})
	}
}
