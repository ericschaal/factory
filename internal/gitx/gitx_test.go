package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/sh"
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
	run(t, dir, "commit", "--quiet", "--allow-empty", "-m", "Start CI again")
	emptyOnReviewed := run(t, dir, "rev-parse", "HEAD")
	run(t, dir, "reset", "--quiet", "--hard", reviewed)
	run(t, dir, "merge", "--quiet", "--no-edit", "main")
	merged := run(t, dir, "rev-parse", "HEAD")
	run(t, dir, "commit", "--quiet", "--allow-empty", "-m", "Start CI again")
	emptyOnMerged := run(t, dir, "rev-parse", "HEAD")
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
		{"empty commit on reviewed", reviewed, emptyOnReviewed, true},
		{"clean merge of newer base", reviewed, merged, true},
		{"empty commit on clean merge", reviewed, emptyOnMerged, true},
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
		{"unknown sha", strings.Repeat("1", len(sha)), false},
		{"tree", run(t, dir, "rev-parse", "HEAD^{tree}"), false},
		{"blob", run(t, dir, "rev-parse", "HEAD:a.txt"), false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.Exists(t.Context(), tc.sha)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("Exists(%q) = %v, want %v", tc.sha, got, tc.want)
			}
		})
	}
}

func TestExistsUnreadableCommit(t *testing.T) {
	needGit(t)
	if os.Geteuid() == 0 {
		t.Skip("root can read files without read permissions")
	}
	dir := newRepo(t)
	sha := commit(t, dir, "first", map[string]string{"a.txt": "a"})
	if err := os.Chmod(filepath.Join(dir, ".git", "objects", sha[:2], sha[2:]), 0); err != nil {
		t.Fatal(err)
	}
	r := &Repo{Dir: dir}
	if found, err := r.Exists(t.Context(), sha); found || sh.Code(err) == 0 {
		t.Errorf("unreadable commit = %v, %v, want Git failure", found, err)
	}
}

func withoutShowRefExists(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	const script = `#!/bin/sh
case " $* " in
    *" show-ref --exists "*) exit 129 ;;
esac
exec "$REAL_GIT" "$@"
`
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", git)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestLookupErrors(t *testing.T) {
	needGit(t)
	t.Run("installed Git", checkLookups)
	t.Run("Git without show-ref --exists", func(t *testing.T) {
		withoutShowRefExists(t)
		checkLookups(t)
	})
}

func checkLookups(t *testing.T) {
	t.Helper()
	dir := newRepo(t)
	sha := commit(t, dir, "first", map[string]string{"a.txt": "a"})
	run(t, dir, "branch", "other/refs/heads/missing")
	r := &Repo{Dir: dir}
	if found, err := r.hasRef(t.Context(), "refs/heads/main"); err != nil || !found {
		t.Errorf("main ref = %v, %v, want present", found, err)
	}
	if found, err := r.hasRef(t.Context(), "refs/heads/missing"); err != nil || found {
		t.Errorf("missing ref = %v, %v, want absent", found, err)
	}

	r.env = []string{"GIT_DIR=missing"}
	if found, err := r.Exists(t.Context(), sha); found || sh.Code(err) != 128 {
		t.Errorf("commit in missing repository = %v, %v, want Git failure", found, err)
	}
	if found, err := r.hasRef(t.Context(), "refs/heads/main"); found || sh.Code(err) != 128 {
		t.Errorf("ref in missing repository = %v, %v, want Git failure", found, err)
	}
	if found, err := r.Exists(t.Context(), ""); err != nil || found {
		t.Errorf("empty SHA = %v, %v, want absent", found, err)
	}
}

// symlinkedClone makes a bare remote with one commit on main and clones it,
// all under a directory reached through a symlink, and returns the clone's
// path unresolved.
func symlinkedClone(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(root, "seed")
	remote := filepath.Join(root, "remote.git")
	dir := filepath.Join(root, "repo")
	if err := os.Mkdir(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, seed, "init", "--quiet", "-b", "main")
	configure(t, seed)
	commit(t, seed, "start", map[string]string{"a.txt": "a\n"})
	run(t, root, "clone", "--quiet", "--bare", seed, remote)
	run(t, root, "clone", "--quiet", remote, dir)
	configure(t, dir)
	return dir
}

func TestCleanupBelowLooseRef(t *testing.T) {
	needGit(t)
	t.Setenv("GIT_DEFAULT_REF_FORMAT", "files")
	dir := newRepo(t)
	sha := commit(t, dir, "first", map[string]string{"a.txt": "a"})
	r := &Repo{Dir: dir}
	parents := []string{"refs/heads/bead", "refs/remotes/origin/bead"}
	for _, ref := range parents {
		if err := r.UpdateRef(t.Context(), ref, sha); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.DeleteRef(t.Context(), "refs/heads/bead/b-1"); err != nil {
		t.Errorf("DeleteRef: %v", err)
	}
	if err := r.RemoveBranch(t.Context(), "bead/b-1"); err != nil {
		t.Errorf("RemoveBranch: %v", err)
	}
	for _, ref := range parents {
		if got, err := r.Head(t.Context(), ref); err != nil || got != sha {
			t.Errorf("parent %s after cleanup = %q, %v", ref, got, err)
		}
	}
}

func TestRemoveBranchInspectionErrors(t *testing.T) {
	needGit(t)
	r := &Repo{Dir: newRepo(t), env: []string{"GIT_DIR=missing"}}
	err := r.RemoveBranch(t.Context(), "bead/b-1")
	if err == nil {
		t.Fatal("RemoveBranch succeeded with an unreadable repository")
	}
	for _, step := range []string{
		"worktree prune", "worktree list", "refs/heads/bead/b-1", "refs/remotes/origin/bead/b-1",
	} {
		if !strings.Contains(err.Error(), step) {
			t.Errorf("RemoveBranch error missing %q: %v", step, err)
		}
	}
}

func TestRemoveBranch(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T, r *Repo)
	}{
		{"a branch", func(t *testing.T, r *Repo) {
			run(t, r.Dir, "branch", "bead/bead-1", "origin/main")
		}},
		{"a branch pushed", func(t *testing.T, r *Repo) {
			run(t, r.Dir, "branch", "bead/bead-1", "origin/main")
			run(t, r.Dir, "push", "--quiet", "origin", "bead/bead-1")
		}},
		{"gone already", func(*testing.T, *Repo) {}},
		{"checked out in a linked worktree", func(t *testing.T, r *Repo) {
			run(t, r.Dir, "worktree", "add", "--quiet", "-b", "bead/bead-1", filepath.Join(r.WorktreesDir(), "bead-1"), "origin/main")
		}},
		{"in a linked worktree whose folder is gone", func(t *testing.T, r *Repo) {
			wt := filepath.Join(r.WorktreesDir(), "bead-1")
			run(t, r.Dir, "worktree", "add", "--quiet", "-b", "bead/bead-1", wt, "origin/main")
			if err := os.RemoveAll(wt); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := symlinkedClone(t)
			r := &Repo{Dir: dir}
			c.prepare(t, r)
			if err := r.RemoveBranch(ctx, "bead/bead-1"); err != nil {
				t.Fatal(err)
			}
			if found, err := r.hasRef(ctx, "refs/heads/bead/bead-1"); err != nil {
				t.Fatal(err)
			} else if found {
				t.Error("local branch bead/bead-1 still exists")
			}
			if out := run(t, dir, "ls-remote", "origin", "refs/heads/bead/bead-1"); out != "" {
				t.Errorf("origin still has the branch: %s", out)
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
	dir := symlinkedClone(t)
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
	run(t, dir, "branch", "bead/bead-1")
	run(t, dir, "push", "--quiet", "--no-verify", "origin", "bead/bead-1")
	if err := r.CheckoutDetached(ctx, filepath.Join(r.WorktreesDir(), "check"), "origin/main"); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveBranch(ctx, "bead/bead-1"); err != nil {
		t.Fatal(err)
	}
	if got := ran(t, markers); len(got) != 0 {
		t.Errorf("CheckoutDetached and RemoveBranch ran hooks %v", got)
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
	run(t, dir, "worktree", "add", "--quiet", "-b", "bead/b-3", filepath.Join(r.WorktreesDir(), "b-3"), "main")
	got, err := r.BeadBranches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"bead/b-1", "bead/b-2", "bead/b-3"}
	if !slices.Equal(got, want) {
		t.Errorf("BeadBranches = %v, want %v", got, want)
	}
}

func TestCheckoutDetachedObjectFormat(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			// git's default format is the other one, as a lead's global
			// init.defaultObjectFormat could make it.
			other := map[string]string{"sha1": "sha256", "sha256": "sha1"}[format]
			t.Setenv("GIT_DEFAULT_HASH", other)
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

			path := filepath.Join(r.WorktreesDir(), "plan")
			if err := r.CheckoutDetached(ctx, path, "origin/main"); err != nil {
				t.Fatal(err)
			}
			if got := run(t, path, "rev-parse", "--show-object-format"); got != format {
				t.Errorf("clone object format %s, want %s", got, format)
			}
			if got, want := run(t, path, "rev-parse", "HEAD"), run(t, host, "rev-parse", "origin/main"); got != want {
				t.Errorf("clone at %s, want %s", got, want)
			}
		})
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
