package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// needGit skips the test when git is not on PATH, and keeps the user's own
// git config (signing, hooks, default branch) out of the test.
func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// run runs git in dir and returns its trimmed output, failing the test on error.
func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// configure sets the identity commits in dir are made with.
func configure(t *testing.T, dir string) {
	t.Helper()
	run(t, dir, "config", "user.name", "Test")
	run(t, dir, "config", "user.email", "test@example.com")
}

// newRepo creates a repo on branch main in a fresh temporary directory.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "--quiet", "-b", "main")
	configure(t, dir)
	return dir
}

// commit writes files (name to content) in dir, commits them and returns the
// new commit's sha.
func commit(t *testing.T, dir, msg string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		run(t, dir, "add", name)
	}
	run(t, dir, "commit", "--quiet", "-m", msg)
	return run(t, dir, "rev-parse", "HEAD")
}

func TestCleanUpdate(t *testing.T) {
	needGit(t)
	dir := newRepo(t)
	commit(t, dir, "start", map[string]string{"a.txt": "a\n", "shared.txt": "one\n"})

	// A feature branch, reviewed, then brought up to date with a newer main.
	run(t, dir, "checkout", "--quiet", "-b", "feature")
	reviewed := commit(t, dir, "feature", map[string]string{"f.txt": "f\n"})
	run(t, dir, "checkout", "--quiet", "main")
	commit(t, dir, "main moves", map[string]string{"shared.txt": "two\n"})
	run(t, dir, "checkout", "--quiet", "feature")
	run(t, dir, "merge", "--quiet", "--no-edit", "main")
	merged := run(t, dir, "rev-parse", "HEAD")
	extra := commit(t, dir, "more after review", map[string]string{"f.txt": "f2\n"})

	// A branch whose reviewed change conflicts with main, resolved by hand.
	run(t, dir, "checkout", "--quiet", "-b", "clash", reviewed+"~1")
	clashReviewed := commit(t, dir, "clash", map[string]string{"shared.txt": "three\n"})
	if out, err := exec.Command("git", "-C", dir, "merge", "--no-edit", "main").CombinedOutput(); err == nil {
		t.Fatalf("merging main into clash should conflict:\n%s", out)
	}
	clashHead := commit(t, dir, "resolve", map[string]string{"shared.txt": "two and three\n"})

	r := &Repo{Dir: dir}
	ctx := context.Background()
	for _, tc := range []struct {
		name           string
		reviewed, head string
		want           bool
	}{
		{"reviewed is head", reviewed, reviewed, true},
		{"clean merge of newer base", reviewed, merged, true},
		{"commit on top of the merge", reviewed, extra, false},
		{"merging base conflicts", clashReviewed, clashHead, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.CleanUpdate(ctx, tc.reviewed, tc.head, "main")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("CleanUpdate = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsAncestor(t *testing.T) {
	needGit(t)
	dir := newRepo(t)
	first := commit(t, dir, "first", map[string]string{"a.txt": "a\n"})
	second := commit(t, dir, "second", map[string]string{"a.txt": "b\n"})

	r := &Repo{Dir: dir}
	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{"older is ancestor of newer", first, second, true},
		{"newer is not ancestor of older", second, first, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.IsAncestor(context.Background(), tc.a, tc.b)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("IsAncestor = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExists(t *testing.T) {
	needGit(t)
	dir := newRepo(t)
	sha := commit(t, dir, "first", map[string]string{"a.txt": "a\n"})

	r := &Repo{Dir: dir}
	for _, tc := range []struct {
		name string
		sha  string
		want bool
	}{
		{"existing commit", sha, true},
		{"unknown sha", strings.Repeat("0", 39) + "1", false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := r.Exists(context.Background(), tc.sha); got != tc.want {
				t.Errorf("Exists(%q) = %v, want %v", tc.sha, got, tc.want)
			}
		})
	}
}

// symlinkedClone makes a bare remote with one commit on main and clones it,
// all under a directory reached through a symlink, and returns the clone's
// path unresolved and that commit's sha.
func symlinkedClone(t *testing.T) (dir, baseSHA string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(root, "seed")
	remote := filepath.Join(root, "remote.git")
	dir = filepath.Join(root, "repo")
	if err := os.Mkdir(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, seed, "init", "--quiet", "-b", "main")
	configure(t, seed)
	baseSHA = commit(t, seed, "start", map[string]string{"a.txt": "a\n"})
	run(t, root, "clone", "--quiet", "--bare", seed, remote)
	run(t, root, "clone", "--quiet", remote, dir)
	configure(t, dir)
	return dir, baseSHA
}

// cloneOrigin clones dir's origin remote into a fresh temporary directory so a
// test can advance the remote independently of dir.
func cloneOrigin(t *testing.T, dir string) string {
	t.Helper()
	remote := run(t, dir, "remote", "get-url", "origin")
	other := filepath.Join(t.TempDir(), "other")
	run(t, filepath.Dir(other), "clone", "--quiet", remote, other)
	configure(t, other)
	return other
}

func TestPrepareWorktree(t *testing.T) {
	needGit(t)
	ctx := context.Background()

	// prepare runs PrepareWorktree for bead-1 and checks that it returns the
	// bead's worktree path, resolved, with bead/bead-1 checked out at want.
	prepare := func(t *testing.T, r *Repo, want string) string {
		t.Helper()
		path, err := r.PrepareWorktree(ctx, "bead-1", "bead/bead-1", "main")
		if err != nil {
			t.Fatal(err)
		}
		wantPath, err := filepath.EvalSymlinks(r.WorktreePath("bead-1"))
		if err != nil {
			t.Fatal(err)
		}
		if path != wantPath {
			t.Errorf("path = %q, want %q", path, wantPath)
		}
		if got := run(t, path, "rev-parse", "--abbrev-ref", "HEAD"); got != "bead/bead-1" {
			t.Errorf("worktree branch = %q, want bead/bead-1", got)
		}
		if got := run(t, path, "rev-parse", "HEAD"); got != want {
			t.Errorf("worktree HEAD = %s, want %s", got, want)
		}
		return path
	}

	t.Run("creates the branch from origin/base", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		prepare(t, &Repo{Dir: dir}, baseSHA)
	})

	t.Run("creates the branch from origin/branch", func(t *testing.T) {
		dir, _ := symlinkedClone(t)
		other := cloneOrigin(t, dir)
		run(t, other, "checkout", "--quiet", "-b", "bead/bead-1")
		remoteSHA := commit(t, other, "remote work", map[string]string{"r.txt": "r\n"})
		run(t, other, "push", "--quiet", "origin", "bead/bead-1")
		// Advance origin/main past the fork point so falling through to
		// origin/main would not fast-forward to origin/bead/bead-1.
		run(t, other, "checkout", "--quiet", "main")
		commit(t, other, "main moves", map[string]string{"m.txt": "m\n"})
		run(t, other, "push", "--quiet", "origin", "main")
		run(t, dir, "fetch", "--quiet", "origin")

		prepare(t, &Repo{Dir: dir}, remoteSHA)
	})

	t.Run("reuses the existing worktree", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA)
		if again := prepare(t, r, baseSHA); again != path {
			t.Errorf("second call path = %q, want %q", again, path)
		}
	})

	t.Run("recreates a worktree whose folder was deleted", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA)
		configure(t, path)
		work := commit(t, path, "work", map[string]string{"b.txt": "b\n"})
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		prepare(t, r, work)
	})

	t.Run("fast-forwards an existing worktree behind origin/branch", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA)
		run(t, path, "push", "--quiet", "origin", "bead/bead-1")

		other := cloneOrigin(t, dir)
		run(t, other, "checkout", "--quiet", "-b", "bead/bead-1", "origin/bead/bead-1")
		remoteSHA := commit(t, other, "remote update", map[string]string{"r.txt": "r\n"})
		run(t, other, "push", "--quiet", "origin", "bead/bead-1")
		run(t, dir, "fetch", "--quiet", "origin")

		if again := prepare(t, r, remoteSHA); again != path {
			t.Errorf("second call path = %q, want %q", again, path)
		}
	})

	t.Run("errors when local branch and origin/branch diverged", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA)
		configure(t, path)
		commit(t, path, "local work", map[string]string{"local.txt": "l\n"})

		other := cloneOrigin(t, dir)
		run(t, other, "checkout", "--quiet", "-b", "bead/bead-1")
		commit(t, other, "remote work", map[string]string{"remote.txt": "r\n"})
		run(t, other, "push", "--quiet", "origin", "bead/bead-1")
		run(t, dir, "fetch", "--quiet", "origin")

		got, err := r.PrepareWorktree(ctx, "bead-1", "bead/bead-1", "main")
		if err == nil || !strings.Contains(err.Error(), "cannot fast-forward") {
			t.Errorf("PrepareWorktree = %q, %v; want error containing %q", got, err, "cannot fast-forward")
		}
	})

	t.Run("keeps HEAD when worktree is ahead of origin/branch", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA)
		configure(t, path)
		run(t, path, "push", "--quiet", "origin", "bead/bead-1")
		run(t, dir, "fetch", "--quiet", "origin")
		localSHA := commit(t, path, "local work", map[string]string{"local.txt": "l\n"})

		if again := prepare(t, r, localSHA); again != path {
			t.Errorf("second call path = %q, want %q", again, path)
		}
	})
}

func TestPrepareWorktreeBranchInMainCheckout(t *testing.T) {
	needGit(t)
	dir, _ := symlinkedClone(t)
	run(t, dir, "checkout", "--quiet", "-b", "bead/bead-1")

	r := &Repo{Dir: dir}
	path, err := r.PrepareWorktree(context.Background(), "bead-1", "bead/bead-1", "main")
	if err == nil || !strings.Contains(err.Error(), "checked out in the main checkout") {
		t.Errorf("PrepareWorktree = %q, %v; want the main-checkout error", path, err)
	}
}

func TestRemoveBeadDeletedFolder(t *testing.T) {
	needGit(t)
	dir, _ := symlinkedClone(t)
	r := &Repo{Dir: dir}
	ctx := context.Background()
	path, err := r.PrepareWorktree(ctx, "bead-1", "bead/bead-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveBead(ctx, "bead-1", "bead/bead-1"); err != nil {
		t.Fatal(err)
	}
	if r.hasRef(ctx, "refs/heads/bead/bead-1") {
		t.Error("local branch bead/bead-1 still exists")
	}
	if out := run(t, dir, "worktree", "list", "--porcelain"); strings.Contains(out, "bead-1") {
		t.Errorf("worktree still registered:\n%s", out)
	}
}

// TestHooksDoNotRun checks that the git commands the dispatcher runs on a
// run's work skip the repository's hooks, which a run can write when
// core.hooksPath points at a tracked folder.
func TestHooksDoNotRun(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir, _ := symlinkedClone(t)
	markers := t.TempDir()

	// Each hook leaves a file named after itself in markers.
	hooks := []string{"pre-push", "post-checkout", "post-merge"}
	if err := os.Mkdir(filepath.Join(dir, ".husky"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range hooks {
		script := "#!/bin/sh\ntouch '" + filepath.Join(markers, h) + "'\n"
		if err := os.WriteFile(filepath.Join(dir, ".husky", h), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run(t, dir, "add", ".husky")
	run(t, dir, "commit", "--quiet", "-m", "hooks")
	run(t, dir, "config", "core.hooksPath", ".husky")

	ran := func(t *testing.T) []string {
		t.Helper()
		var got []string
		for _, h := range hooks {
			if _, err := os.Stat(filepath.Join(markers, h)); err == nil {
				got = append(got, h)
				if err := os.Remove(filepath.Join(markers, h)); err != nil {
					t.Fatal(err)
				}
			}
		}
		return got
	}

	// Control: plain git runs every hook, so their absence below is the
	// override at work and not a hook that cannot run.
	run(t, dir, "push", "--quiet", "origin", "main")
	run(t, dir, "checkout", "--quiet", "-b", "control")
	commit(t, dir, "control", map[string]string{"c.txt": "c\n"})
	run(t, dir, "checkout", "--quiet", "main")
	run(t, dir, "merge", "--quiet", "--ff-only", "control")
	if got := ran(t); strings.Join(got, ",") != strings.Join(hooks, ",") {
		t.Fatalf("plain git ran hooks %v, want %v", got, hooks)
	}

	r := &Repo{Dir: dir}
	path, err := r.PrepareWorktree(ctx, "bead-1", "bead/bead-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := ran(t); len(got) != 0 {
		t.Errorf("PrepareWorktree ran hooks %v", got)
	}

	configure(t, path)
	commit(t, path, "work", map[string]string{"b.txt": "b\n"})
	if err := r.Push(ctx, path, "bead/bead-1"); err != nil {
		t.Fatal(err)
	}
	if got := ran(t); len(got) != 0 {
		t.Errorf("Push ran hooks %v", got)
	}

	commit(t, dir, "main moves", map[string]string{"m.txt": "m\n"})
	if conflicts, err := r.MergeBase(ctx, path, "main"); err != nil || conflicts {
		t.Fatalf("MergeBase = %v, %v; want a clean merge", conflicts, err)
	}
	if got := ran(t); len(got) != 0 {
		t.Errorf("MergeBase ran hooks %v", got)
	}
}

func TestBranchWorktrees(t *testing.T) {
	needGit(t)
	dir, base := symlinkedClone(t)
	r := &Repo{Dir: dir}
	ctx := context.Background()
	if _, err := r.PrepareWorktree(ctx, "bead-1", "bead/other", "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckoutDetached(ctx, r.ReviewPath("bead-1"), base); err != nil {
		t.Fatal(err)
	}
	// A worktree outside WorktreesDir is not a bead's.
	run(t, dir, "worktree", "add", "--quiet", "-b", "elsewhere", filepath.Join(t.TempDir(), "elsewhere"), "main")

	got, err := r.BranchWorktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Worktree{{Name: "bead-1", Branch: "bead/other"}}
	if !slices.Equal(got, want) {
		t.Errorf("BranchWorktrees = %v, want %v", got, want)
	}
}

func TestBeadBranches(t *testing.T) {
	needGit(t)
	dir := newRepo(t)
	commit(t, dir, "init", map[string]string{"a": "a"})
	r := &Repo{Dir: dir}
	ctx := context.Background()
	if got, err := r.BeadBranches(ctx); err != nil || len(got) != 0 {
		t.Fatalf("BeadBranches with none = %v, %v; want none", got, err)
	}
	for _, b := range []string{"bead/b-2", "bead/b-1", "feature", "beadlike"} {
		run(t, dir, "branch", b)
	}
	// One checked out in a worktree is listed too.
	run(t, dir, "worktree", "add", "--quiet", "-b", "bead/b-3", r.WorktreePath("b-3"), "main")
	got, err := r.BeadBranches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"bead/b-1", "bead/b-2", "bead/b-3"}
	if !slices.Equal(got, want) {
		t.Errorf("BeadBranches = %v, want %v", got, want)
	}
}

func TestBranchPaths(t *testing.T) {
	needGit(t)
	dir := newRepo(t)
	ctx := context.Background()
	write := func(msg string, files map[string]string) string {
		t.Helper()
		for name := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return commit(t, dir, msg, files)
	}
	base := write("init", map[string]string{"a.txt": "a\n", ".github/workflows/ci.yml": "on: push\n", ".github/workflows/old.yml": "on: push\n"})
	run(t, dir, "checkout", "--quiet", "-b", "bead/x")
	write("work", map[string]string{"b.txt": "b\n", ".github/workflows/é.yml": "on: push\n"})
	run(t, dir, "mv", ".github/workflows/old.yml", "moved.yml")
	run(t, dir, "commit", "--quiet", "-m", "move")
	// The base moves on after the branch left it; the branch then merges it.
	run(t, dir, "checkout", "--quiet", "main")
	write("main moves", map[string]string{".github/workflows/ci.yml": "on: pull_request\n"})
	run(t, dir, "checkout", "--quiet", "bead/x")
	r := &Repo{Dir: dir}
	want := []string{".github/workflows/old.yml", ".github/workflows/é.yml", "b.txt", "moved.yml"}
	check := func(when string) {
		t.Helper()
		got, err := r.BranchPaths(ctx, "main", "HEAD")
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: BranchPaths = %q, %v; want %q", when, got, err, want)
		}
	}
	check("behind the base")
	run(t, dir, "merge", "--quiet", "--no-edit", "main")
	check("after merging the base")
	if got, err := r.BranchPaths(ctx, base, base); err != nil || len(got) != 0 {
		t.Errorf("no change: BranchPaths = %q, %v", got, err)
	}
	if _, err := r.BranchPaths(ctx, "main", "no-such-ref"); err == nil {
		t.Error("an unknown head gave no error")
	}
}
