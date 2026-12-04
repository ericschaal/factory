package gitx

import (
	"context"
	"fmt"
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

func TestPrepareClone(t *testing.T) {
	needGit(t)
	ctx := context.Background()

	// prepare runs PrepareClone for bead-1 and checks that it returns the
	// bead's clone path, resolved, with bead/bead-1 checked out at want, and
	// that the clone is new or kept as wantNew says.
	prepare := func(t *testing.T, r *Repo, want string, wantNew bool) string {
		t.Helper()
		path, isNew, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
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
		if isNew != wantNew {
			t.Errorf("new clone = %v, want %v", isNew, wantNew)
		}
		if got := run(t, path, "rev-parse", "--abbrev-ref", "HEAD"); got != "bead/bead-1" {
			t.Errorf("clone branch = %q, want bead/bead-1", got)
		}
		if got := run(t, path, "rev-parse", "HEAD"); got != want {
			t.Errorf("clone HEAD = %s, want %s", got, want)
		}
		return path
	}
	// pushed publishes the clone's branch as the dispatcher does.
	pushed := func(t *testing.T, r *Repo) {
		t.Helper()
		if _, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main"); err != nil {
			t.Fatal(err)
		}
		if err := r.Push(ctx, "bead/bead-1"); err != nil {
			t.Fatal(err)
		}
		run(t, r.Dir, "fetch", "--quiet", "origin")
	}
	// remoteWork commits on origin's bead/bead-1 from another checkout.
	remoteWork := func(t *testing.T, dir string, existing bool) string {
		t.Helper()
		other := cloneOrigin(t, dir)
		if existing {
			run(t, other, "checkout", "--quiet", "-b", "bead/bead-1", "origin/bead/bead-1")
		} else {
			run(t, other, "checkout", "--quiet", "-b", "bead/bead-1")
		}
		sha := commit(t, other, "remote work", map[string]string{"r.txt": "r\n"})
		run(t, other, "push", "--quiet", "origin", "bead/bead-1")
		run(t, dir, "fetch", "--quiet", "origin")
		return sha
	}

	t.Run("a plain clone from origin/base", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		path := prepare(t, &Repo{Dir: dir}, baseSHA, true)
		if !isClone(path) || run(t, path, "rev-parse", "--git-common-dir") != ".git" {
			t.Error("the run's folder shares another repository's .git")
		}
		if alt, err := os.ReadFile(filepath.Join(path, ".git", "objects", "info", "alternates")); err == nil {
			t.Errorf("the clone borrows objects: %s", alt)
		}
		// The clone's origin/main is the dispatcher's, not its local main.
		commit(t, dir, "local only", map[string]string{"l.txt": "l\n"})
		run(t, path, "fetch", "--quiet", "origin")
		if got := run(t, path, "rev-parse", "origin/main"); got != baseSHA {
			t.Errorf("the clone's origin/main = %s, want origin's %s", got, baseSHA)
		}
		for _, key := range []string{"user.name", "user.email"} {
			if got, want := run(t, path, "config", key), run(t, dir, "config", key); got != want {
				t.Errorf("the clone's %s = %q, want the repository's %q", key, got, want)
			}
		}
	})

	t.Run("starts at origin/branch", func(t *testing.T) {
		dir, _ := symlinkedClone(t)
		remoteSHA := remoteWork(t, dir, false)
		// Advance origin/main past the fork point so falling through to
		// origin/main would not give origin/bead/bead-1.
		other := cloneOrigin(t, dir)
		commit(t, other, "main moves", map[string]string{"m.txt": "m\n"})
		run(t, other, "push", "--quiet", "origin", "main")
		run(t, dir, "fetch", "--quiet", "origin")

		prepare(t, &Repo{Dir: dir}, remoteSHA, true)
	})

	t.Run("keeps the existing clone", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA, true)
		work := commit(t, path, "work", map[string]string{"b.txt": "b\n"})
		if err := os.WriteFile(filepath.Join(path, "edit.txt"), []byte("uncommitted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		prepare(t, r, work, false)
		if _, err := os.Stat(filepath.Join(path, "edit.txt")); err != nil {
			t.Errorf("the kept clone lost an uncommitted file: %v", err)
		}
	})

	t.Run("a clone whose folder was deleted starts at the work it handed over", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA, true)
		work := commit(t, path, "work", map[string]string{"b.txt": "b\n"})
		if _, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main"); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		prepare(t, r, work, true)
	})

	t.Run("replaces a clean clone behind origin/branch", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA, true)
		commit(t, path, "work", map[string]string{"b.txt": "b\n"})
		pushed(t, r)
		remoteSHA := remoteWork(t, dir, true)
		prepare(t, r, remoteSHA, true)
	})

	t.Run("errors when a clone behind origin/branch has uncommitted changes", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA, true)
		commit(t, path, "work", map[string]string{"b.txt": "b\n"})
		pushed(t, r)
		remoteWork(t, dir, true)
		if err := os.WriteFile(filepath.Join(path, "edit.txt"), []byte("uncommitted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
		if err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
			t.Errorf("PrepareClone = %q, %v; want the uncommitted-changes error", got, err)
		}
		if _, err := os.Stat(filepath.Join(path, "edit.txt")); err != nil {
			t.Errorf("the uncommitted file is gone: %v", err)
		}
	})

	t.Run("errors when the clone and origin/branch diverged", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA, true)
		commit(t, path, "local work", map[string]string{"local.txt": "l\n"})
		remoteWork(t, dir, false)

		got, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
		if err == nil || !strings.Contains(err.Error(), "cannot fast-forward") {
			t.Errorf("PrepareClone = %q, %v; want error containing %q", got, err, "cannot fast-forward")
		}
	})

	t.Run("keeps the clone when it is ahead of origin/branch", func(t *testing.T) {
		dir, baseSHA := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path := prepare(t, r, baseSHA, true)
		commit(t, path, "pushed", map[string]string{"p.txt": "p\n"})
		pushed(t, r)
		localSHA := commit(t, path, "local work", map[string]string{"local.txt": "l\n"})
		prepare(t, r, localSHA, false)
	})

	t.Run("replaces a linked worktree from before clones", func(t *testing.T) {
		dir, _ := symlinkedClone(t)
		r := &Repo{Dir: dir}
		wt := r.WorktreePath("bead-1")
		run(t, dir, "worktree", "add", "--quiet", "-b", "bead/bead-1", wt, "origin/main")
		work := commit(t, wt, "work", map[string]string{"b.txt": "b\n"})
		if err := os.WriteFile(filepath.Join(wt, "edit.txt"), []byte("uncommitted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main"); err == nil || !strings.Contains(err.Error(), "linked worktree") {
			t.Fatalf("PrepareClone = %q, %v; want the linked-worktree error", got, err)
		}
		if err := os.Remove(filepath.Join(wt, "edit.txt")); err != nil {
			t.Fatal(err)
		}
		if path := prepare(t, r, work, true); !isClone(path) {
			t.Error("the linked worktree is still there")
		}
	})

	t.Run("replaces a linked worktree whose folder is gone", func(t *testing.T) {
		for _, relative := range []bool{false, true} {
			t.Run(fmt.Sprintf("relative paths %v", relative), func(t *testing.T) {
				dir, _ := symlinkedClone(t)
				r := &Repo{Dir: dir}
				wt := r.WorktreePath("bead-1")
				if relative {
					run(t, dir, "config", "worktree.useRelativePaths", "true")
				}
				run(t, dir, "worktree", "add", "--quiet", "-b", "bead/bead-1", wt, "origin/main")
				rec, err := os.ReadFile(filepath.Join(dir, ".git", "worktrees", "bead-1", "gitdir"))
				if err != nil {
					t.Fatal(err)
				}
				if relative && filepath.IsAbs(strings.TrimSpace(string(rec))) {
					t.Skip("this git does not support worktree.useRelativePaths")
				}
				work := commit(t, wt, "work", map[string]string{"b.txt": "b\n"})
				if err := os.RemoveAll(wt); err != nil {
					t.Fatal(err)
				}
				if path := prepare(t, r, work, true); !isClone(path) {
					t.Error("the new folder is not a clone")
				}
				if list := run(t, dir, "worktree", "list", "--porcelain"); strings.Contains(list, "bead-1") {
					t.Errorf("git still lists the linked worktree:\n%s", list)
				}
			})
		}
	})
}

func TestPrepareCloneBranchInMainCheckout(t *testing.T) {
	needGit(t)
	dir, _ := symlinkedClone(t)
	run(t, dir, "checkout", "--quiet", "-b", "bead/bead-1")

	r := &Repo{Dir: dir}
	path, _, err := r.PrepareClone(context.Background(), "bead-1", "bead/bead-1", "main")
	if err == nil || !strings.Contains(err.Error(), "checked out in the main checkout") {
		t.Errorf("PrepareClone = %q, %v; want the main-checkout error", path, err)
	}
}

func TestCloneState(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir, baseSHA := symlinkedClone(t)
	r := &Repo{Dir: dir}
	path, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	state := func(t *testing.T) State {
		t.Helper()
		s, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got, want := state(t), (State{Head: baseSHA, Clean: true}); got != want {
		t.Fatalf("a new clone's state = %+v, want %+v", got, want)
	}
	work := commit(t, path, "work", map[string]string{"b.txt": "b\n", ".gitignore": "ignored.txt\n"})
	if err := os.WriteFile(filepath.Join(path, "ignored.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := state(t), (State{Head: work, Clean: true, Ahead: 1}); got != want {
		t.Fatalf("after a commit, state = %+v, want %+v", got, want)
	}
	if got := run(t, dir, "rev-parse", "refs/heads/bead/bead-1"); got != work {
		t.Errorf("the repository's branch = %s, want the clone's head %s", got, work)
	}
	for _, c := range []struct {
		name string
		file string // written in the clone, then removed
		body string
	}{
		{"an untracked file", "new.txt", "n\n"},
		{"a changed file", "b.txt", "changed\n"},
		{"a merge in progress", filepath.Join(".git", "MERGE_HEAD"), baseSHA + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			old, _ := os.ReadFile(filepath.Join(path, c.file))
			if err := os.WriteFile(filepath.Join(path, c.file), []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if state(t).Clean {
				t.Error("the clone counts as clean")
			}
			if old == nil {
				err = os.Remove(filepath.Join(path, c.file))
			} else {
				err = os.WriteFile(filepath.Join(path, c.file), old, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !state(t).Clean {
				t.Error("the clone does not count as clean again")
			}
		})
	}
}

func TestMergeBase(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	// setup gives a clone with a commit on b.txt, kept from an earlier run,
	// and moves origin/main with a commit to file.
	setup := func(t *testing.T, file string) (*Repo, string) {
		t.Helper()
		dir, _ := symlinkedClone(t)
		r := &Repo{Dir: dir}
		path, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
		if err != nil {
			t.Fatal(err)
		}
		commit(t, path, "work", map[string]string{"b.txt": "b\n"})
		other := cloneOrigin(t, dir)
		commit(t, other, "main moves", map[string]string{file: "main\n"})
		run(t, other, "push", "--quiet", "origin", "main")
		run(t, dir, "fetch", "--quiet", "origin")
		return r, path
	}
	merge := func(t *testing.T, r *Repo) (bool, bool) {
		t.Helper()
		replaced, conflicts, err := r.MergeBase(ctx, "bead-1", "bead/bead-1", "origin/main", false)
		if err != nil {
			t.Fatal(err)
		}
		return replaced, conflicts
	}

	t.Run("clean, in a new clone", func(t *testing.T) {
		r, path := setup(t, "m.txt")
		if replaced, conflicts := merge(t, r); !replaced || conflicts {
			t.Fatalf("MergeBase = replaced %v, conflicts %v; want a clean merge in a new clone", replaced, conflicts)
		}
		if got := run(t, path, "log", "-1", "--format=%p"); len(strings.Fields(got)) != 2 {
			t.Errorf("the head is not a merge: parents %q", got)
		}
		// The branch has the base now: nothing more to merge.
		if replaced, conflicts := merge(t, r); replaced || conflicts {
			t.Errorf("a second MergeBase = replaced %v, conflicts %v; want neither", replaced, conflicts)
		}
	})

	t.Run("conflicts are left in place", func(t *testing.T) {
		r, path := setup(t, "b.txt")
		if replaced, conflicts := merge(t, r); !replaced || !conflicts {
			t.Fatalf("MergeBase = replaced %v, conflicts %v; want conflicts in a new clone", replaced, conflicts)
		}
		if out := run(t, path, "status", "--porcelain"); !strings.Contains(out, "AA b.txt") {
			t.Errorf("no conflict left in the clone:\n%s", out)
		}
		// An interrupted run's clone, mid-merge, is kept as it is.
		if replaced, conflicts := merge(t, r); replaced || !conflicts {
			t.Errorf("a second MergeBase = replaced %v, conflicts %v; want the same clone, still in conflict", replaced, conflicts)
		}
	})

	t.Run("uncommitted changes are not thrown away", func(t *testing.T) {
		r, path := setup(t, "m.txt")
		if err := os.WriteFile(filepath.Join(path, "edit.txt"), []byte("uncommitted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.MergeBase(ctx, "bead-1", "bead/bead-1", "origin/main", false); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
			t.Fatalf("MergeBase = %v; want the uncommitted-changes error", err)
		}
		if _, err := os.Stat(filepath.Join(path, "edit.txt")); err != nil {
			t.Errorf("the uncommitted file is gone: %v", err)
		}
	})
}

func TestRemoveBead(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T, r *Repo)
	}{
		{"a clone", func(t *testing.T, r *Repo) {
			if _, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main"); err != nil {
				t.Fatal(err)
			}
			if _, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main"); err != nil {
				t.Fatal(err)
			}
		}},
		{"a clone whose folder is gone", func(t *testing.T, r *Repo) {
			path, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main"); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		}},
		{"a linked worktree from before clones", func(t *testing.T, r *Repo) {
			run(t, r.Dir, "worktree", "add", "--quiet", "-b", "bead/bead-1", r.WorktreePath("bead-1"), "origin/main")
		}},
		{"a linked worktree whose folder is gone", func(t *testing.T, r *Repo) {
			run(t, r.Dir, "worktree", "add", "--quiet", "-b", "bead/bead-1", r.WorktreePath("bead-1"), "origin/main")
			if err := os.RemoveAll(r.WorktreePath("bead-1")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := symlinkedClone(t)
			r := &Repo{Dir: dir}
			c.prepare(t, r)
			if err := r.RemoveBead(ctx, "bead-1", "bead/bead-1"); err != nil {
				t.Fatal(err)
			}
			if r.hasRef(ctx, "refs/heads/bead/bead-1") {
				t.Error("local branch bead/bead-1 still exists")
			}
			if dirExists(r.WorktreePath("bead-1")) {
				t.Error("the bead's folder still exists")
			}
			if out := run(t, dir, "worktree", "list", "--porcelain"); strings.Contains(out, "bead-1") {
				t.Errorf("worktree still registered:\n%s", out)
			}
		})
	}
}

// marker is a shell command that leaves a file named name in dir, to plant
// where git would run it.
func marker(dir, name string) string { return "touch '" + filepath.Join(dir, name) + "'" }

// ran lists the markers left in dir and removes them.
func ran(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

// TestHooksDoNotRun checks that the git commands the dispatcher runs on a
// run's work skip the repository's hooks, which a run can write when
// core.hooksPath points at a tracked folder.
func TestHooksDoNotRun(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir, _ := symlinkedClone(t)
	markers := t.TempDir()

	hooks := []string{"post-checkout", "post-merge", "pre-push"}
	if err := os.Mkdir(filepath.Join(dir, ".husky"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range hooks {
		if err := os.WriteFile(filepath.Join(dir, ".husky", h), []byte("#!/bin/sh\n"+marker(markers, h)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run(t, dir, "add", ".husky")
	run(t, dir, "commit", "--quiet", "-m", "hooks")
	run(t, dir, "config", "core.hooksPath", ".husky")

	// Control: plain git runs every hook, so their absence below is the
	// override at work and not a hook that cannot run.
	run(t, dir, "push", "--quiet", "origin", "main")
	run(t, dir, "checkout", "--quiet", "-b", "control")
	commit(t, dir, "control", map[string]string{"c.txt": "c\n"})
	run(t, dir, "checkout", "--quiet", "main")
	run(t, dir, "merge", "--quiet", "--ff-only", "control")
	if got := ran(t, markers); !slices.Equal(got, hooks) {
		t.Fatalf("plain git ran hooks %v, want %v", got, hooks)
	}

	r := &Repo{Dir: dir}
	path, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("PrepareClone ran hooks %v", got)
	}

	commit(t, path, "work", map[string]string{"b.txt": "b\n"})
	if _, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main"); err != nil {
		t.Fatal(err)
	}
	if err := r.Push(ctx, "bead/bead-1"); err != nil {
		t.Fatal(err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("CloneState and Push ran hooks %v", got)
	}

	commit(t, dir, "main moves", map[string]string{"m.txt": "m\n"})
	run(t, dir, "push", "--quiet", "origin", "main")
	ran(t, markers)
	if _, conflicts, err := r.MergeBase(ctx, "bead-1", "bead/bead-1", "origin/main", false); err != nil || conflicts {
		t.Fatalf("MergeBase = %v, %v; want a clean merge", conflicts, err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("MergeBase ran hooks %v", got)
	}
}

// TestNothingAClonePlantsRuns checks that nothing a run writes in its clone's
// .git (hooks, and config that names commands) runs when the dispatcher
// reads the clone, replaces it, merges the base into it and pushes its work.
func TestNothingAClonePlantsRuns(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	dir, _ := symlinkedClone(t)
	r := &Repo{Dir: dir}
	markers := t.TempDir()

	// plant writes, as a run could, a hook for everything git does here and
	// config that has git run a command: on status, on reading a file, and
	// on reaching a remote.
	plant := func(t *testing.T, path string) {
		t.Helper()
		for _, h := range []string{"pre-push", "post-checkout", "post-merge", "pre-commit", "pre-merge-commit", "reference-transaction", "pre-receive", "update", "post-update"} {
			if err := os.WriteFile(filepath.Join(path, ".git", "hooks", h), []byte("#!/bin/sh\n"+marker(markers, "hook-"+h)+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		fsmonitor := filepath.Join(path, ".git", "fsmonitor.sh")
		if err := os.WriteFile(fsmonitor, []byte("#!/bin/sh\n"+marker(markers, "fsmonitor")+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"core.fsmonitor":             fsmonitor,
			"core.sshCommand":            marker(markers, "ssh") + ";",
			"filter.planted.clean":       marker(markers, "filter-clean") + "; cat",
			"filter.planted.smudge":      marker(markers, "filter-smudge") + "; cat",
			"uploadpack.packObjectsHook": marker(markers, "pack-objects") + ";",
			"core.pager":                 marker(markers, "pager") + "; cat",
			"diff.external":              marker(markers, "diff"),
		} {
			run(t, path, "config", k, v)
		}
		if err := os.WriteFile(filepath.Join(path, ".git", "info", "attributes"), []byte("* filter=planted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	path, _, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	plant(t, path)
	// Control: git run in the clone follows what was planted.
	commit(t, path, "work", map[string]string{"b.txt": "b\n"})
	run(t, path, "status", "--porcelain")
	if got := ran(t, markers); !slices.Contains(got, "fsmonitor") || !slices.Contains(got, "hook-pre-commit") || !slices.Contains(got, "filter-clean") {
		t.Fatalf("git in the clone ran only %v: the plant does not work", got)
	}

	if s, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main"); err != nil || !s.Clean || s.Ahead != 1 {
		t.Fatalf("CloneState = %+v, %v", s, err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("CloneState ran %v", got)
	}
	if _, isNew, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main"); err != nil || isNew {
		t.Fatalf("PrepareClone = new %v, %v; want the clone kept", isNew, err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("PrepareClone ran %v", got)
	}
	if err := r.Push(ctx, "bead/bead-1"); err != nil {
		t.Fatal(err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("Push ran %v", got)
	}

	// A run makes its clone look like a linked worktree, whose .git file
	// names a repository of the run's: nothing follows it.
	t.Run("a gitdir file", func(t *testing.T) {
		fake, _, err := r.PrepareClone(ctx, "bead-2", "bead/bead-2", "main")
		if err != nil {
			t.Fatal(err)
		}
		plant(t, fake)
		if err := os.Rename(filepath.Join(fake, ".git"), filepath.Join(fake, ".evil-git")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fake, ".git"), []byte("gitdir: .evil-git\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run(t, fake, "config", "core.fsmonitor", filepath.Join(fake, ".evil-git", "fsmonitor.sh"))
		// Control: git run there follows the file.
		run(t, fake, "status", "--porcelain")
		if got := ran(t, markers); !slices.Contains(got, "fsmonitor") {
			t.Fatalf("git in the folder ran only %v: the plant does not work", got)
		}
		if got, _, err := r.PrepareClone(ctx, "bead-2", "bead/bead-2", "main"); err == nil {
			t.Errorf("PrepareClone = %q, want an error", got)
		}
		// Whether it reads the branch or not, it runs nothing.
		_, _ = r.CloneState(ctx, "bead-2", "bead/bead-2", "origin/main")
		if got := ran(t, markers); len(got) != 0 {
			t.Errorf("PrepareClone and CloneState ran %v", got)
		}
		if err := r.RemoveBead(ctx, "bead-2", "bead/bead-2"); err != nil {
			t.Fatal(err)
		}
		if got := ran(t, markers); len(got) != 0 {
			t.Errorf("RemoveBead ran %v", got)
		}
	})

	// The base moves: the merge is made in a new clone, without the plant.
	other := cloneOrigin(t, dir)
	commit(t, other, "main moves", map[string]string{"m.txt": "m\n"})
	run(t, other, "push", "--quiet", "origin", "main")
	run(t, dir, "fetch", "--quiet", "origin")
	if replaced, conflicts, err := r.MergeBase(ctx, "bead-1", "bead/bead-1", "origin/main", false); err != nil || !replaced || conflicts {
		t.Fatalf("MergeBase = replaced %v, conflicts %v, %v", replaced, conflicts, err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("MergeBase ran %v", got)
	}

	// origin's branch moves past a planted clone: it is replaced.
	plant(t, path)
	if _, err := r.CloneState(ctx, "bead-1", "bead/bead-1", "origin/main"); err != nil {
		t.Fatal(err)
	}
	if err := r.Push(ctx, "bead/bead-1"); err != nil {
		t.Fatal(err)
	}
	run(t, other, "fetch", "--quiet", "origin")
	run(t, other, "checkout", "--quiet", "-b", "bead/bead-1", "origin/bead/bead-1")
	commit(t, other, "remote work", map[string]string{"r.txt": "r\n"})
	run(t, other, "push", "--quiet", "origin", "bead/bead-1")
	run(t, dir, "fetch", "--quiet", "origin")
	if _, isNew, err := r.PrepareClone(ctx, "bead-1", "bead/bead-1", "main"); err != nil || !isNew {
		t.Fatalf("PrepareClone = new %v, %v; want a new clone", isNew, err)
	}
	plant(t, path)
	if err := r.RemoveBead(ctx, "bead-1", "bead/bead-1"); err != nil {
		t.Fatal(err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("replacing and removing the clone ran %v", got)
	}
}

func TestBeadClones(t *testing.T) {
	needGit(t)
	dir, base := symlinkedClone(t)
	r := &Repo{Dir: dir}
	ctx := context.Background()
	if got, err := r.BeadClones(); err != nil || len(got) != 0 {
		t.Fatalf("BeadClones with none = %v, %v; want none", got, err)
	}
	if _, _, err := r.PrepareClone(ctx, "bead-1", "bead/other", "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckoutDetached(ctx, r.ReviewPath("bead-1"), base); err != nil {
		t.Fatal(err)
	}
	if got := run(t, r.ReviewPath("bead-1"), "rev-parse", "HEAD"); got != base || !isClone(r.ReviewPath("bead-1")) {
		t.Errorf("the detached clone is at %s, want %s", got, base)
	}
	// A linked worktree from before clones is listed too; one outside
	// WorktreesDir is not a bead's.
	run(t, dir, "worktree", "add", "--quiet", "-b", "bead/old", r.WorktreePath("bead-0"), "main")
	run(t, dir, "worktree", "add", "--quiet", "-b", "elsewhere", filepath.Join(t.TempDir(), "elsewhere"), "main")
	// A linked worktree whose .git holds a relative gitdir (what
	// worktree.useRelativePaths writes) is read the same: listed with its
	// branch when on one, left out when detached.
	run(t, dir, "worktree", "add", "--quiet", "-b", "bead/rel", r.WorktreePath("bead-3"), "main")
	run(t, dir, "worktree", "add", "--quiet", "--detach", r.WorktreePath("bead-4"), "main")
	relativeGitdir(t, r.WorktreePath("bead-3"))
	relativeGitdir(t, r.WorktreePath("bead-4"))

	// A clone whose removal stopped halfway has no HEAD left.
	if err := os.MkdirAll(filepath.Join(r.WorktreePath("bead-2"), "left"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := r.BeadClones()
	if err != nil {
		t.Fatal(err)
	}
	want := []BeadClone{{Name: "bead-0", Branch: "bead/old"}, {Name: "bead-1", Branch: "bead/other"}, {Name: "bead-2"}, {Name: "bead-3", Branch: "bead/rel"}}
	if !slices.Equal(got, want) {
		t.Errorf("BeadClones = %v, want %v", got, want)
	}
}

// relativeGitdir rewrites the .git file of the linked worktree at path so its
// gitdir is relative to path, as git does under worktree.useRelativePaths.
func relativeGitdir(t *testing.T, path string) {
	t.Helper()
	gitFile := filepath.Join(path, ".git")
	b, err := os.ReadFile(gitFile)
	if err != nil {
		t.Fatal(err)
	}
	// Both ends with symlinks resolved, so the path is short like git's
	// (../../repo/.git/worktrees/<name>) instead of climbing to /.
	from, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := filepath.EvalSymlinks(strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir:")))
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(from, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitFile, []byte("gitdir: "+rel+"\n"), 0o644); err != nil {
		t.Fatal(err)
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
