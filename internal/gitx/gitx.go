// Package gitx holds the git operations the dispatcher runs on the host: the
// facts the merge line reads (ancestry, clean updates), a run's mirror and
// bundle, and a bead's branches.
package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

// Repo is a main checkout.
type Repo struct {
	Dir string
	env []string // more KEY=value for git
}

// stableLocale keeps Git's diagnostics predictable when they need parsing.
func (r *Repo) stableLocale() *Repo {
	stable := *r
	stable.env = append(slices.Clone(r.env), "LC_ALL=C")
	return &stable
}

func (r *Repo) git(ctx context.Context, args ...string) (string, error) {
	out, err := r.gitRaw(ctx, args...)
	return strings.TrimSpace(out), err
}

// gitRaw runs git in r.Dir with the repository's hooks turned off, and returns
// its output untrimmed. Every git command in this package goes through it:
// the dispatcher runs them on the host with the lead's credentials, and a
// repo whose core.hooksPath points at a tracked folder lets a run write the
// hooks they would otherwise execute (pre-push, post-merge, post-checkout).
func (r *Repo) gitRaw(ctx context.Context, args ...string) (string, error) {
	out, err := sh.RunEnv(ctx, r.Dir, r.env, nil, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	return string(out), err
}

// WorktreesDir is where throwaway clones of the repo live:
// ../<repo>.worktrees, next to the main checkout.
func (r *Repo) WorktreesDir() string {
	d := filepath.Clean(r.Dir)
	return filepath.Join(filepath.Dir(d), filepath.Base(d)+".worktrees")
}

// Fetch fetches origin.
func (r *Repo) Fetch(ctx context.Context) error {
	_, err := r.git(ctx, "fetch", "--quiet", "--prune", "origin")
	return err
}

// Exists reports whether a commit exists locally.
func (r *Repo) Exists(ctx context.Context, sha string) (bool, error) {
	if sha == "" {
		return false, nil
	}
	rev := sha + "^{commit}"
	_, err := r.stableLocale().git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev)
	if e, ok := errors.AsType[*sh.Error](err); ok && e.Code == 1 {
		// An unreadable object can also exit 1, but carries a diagnostic.
		wrongType := "error: " + rev + ": expected commit type, but the object dereferences to "
		switch strings.TrimSpace(e.Stderr) {
		case "", wrongType + "tree type", wrongType + "blob type":
			return false, nil
		}
	}
	return err == nil, err
}

// IsAncestor reports whether a is an ancestor of b.
func (r *Repo) IsAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := r.git(ctx, "merge-base", "--is-ancestor", a, b)
	if err == nil {
		return true, nil
	}
	if sh.Code(err) == 1 {
		return false, nil
	}
	return false, err
}

// CleanUpdate reports whether head is reviewed brought up to date with the
// base branch and nothing else: head's tree equals what merging the base into
// reviewed gives, with no conflict. It is exact, unlike a patch-id
// comparison, which ignores whitespace and changes with nearby context.
func (r *Repo) CleanUpdate(ctx context.Context, reviewed, head, base string) (bool, error) {
	if reviewed == head {
		return true, nil
	}
	mb, err := r.git(ctx, "merge-base", head, base)
	if err != nil {
		return false, err
	}
	tree, err := r.git(ctx, "merge-tree", "--write-tree", reviewed, mb)
	if err != nil {
		if sh.Code(err) == 1 { // conflict
			return false, nil
		}
		return false, err
	}
	headTree, err := r.git(ctx, "rev-parse", head+"^{tree}")
	if err != nil {
		return false, err
	}
	return firstLine(tree) == headTree, nil
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// startRefs is where clone leaves the commit a new clone starts at, for the
// clone to fetch: a commit no ref names cannot be fetched.
const startRefs = "refs/factory/start/"

// clone makes a new clone of this repository at path, with rev checked out:
// on branch, or detached when branch is "". Its origin is this repository,
// as last fetched from its own origin: the clone's origin/<x> is this
// repository's origin/<x>. Its objects are its own copies.
func (r *Repo) clone(ctx context.Context, path, rev, branch string) error {
	sha, err := r.git(ctx, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return fmt.Errorf("no commit %s to clone: %w", rev, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	ref := startRefs + filepath.Base(path)
	if _, err := r.git(ctx, "update-ref", ref, sha); err != nil {
		return err
	}
	defer func() { _, _ = r.git(context.WithoutCancel(ctx), "update-ref", "-d", ref) }()
	// Made with this repository's object format, not git's default: a clone
	// of another format cannot fetch from it.
	format, err := r.git(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	if _, err := r.git(ctx, "init", "--quiet", "--object-format="+format, path); err != nil {
		return err
	}
	c := &Repo{Dir: path}
	steps := [][]string{
		{"remote", "add", "origin", resolved(r.Dir)},
		{"config", "remote.origin.fetch", "+refs/remotes/origin/*:refs/remotes/origin/*"},
		{"fetch", "--quiet", "origin"},
		{"fetch", "--quiet", "origin", ref},
	}
	// The identity this repository commits with, when only its own config
	// gives one.
	for _, key := range []string{"user.name", "user.email"} {
		if v, err := r.git(ctx, "config", "--local", "--get", key); err == nil && v != "" {
			steps = append(steps, []string{"config", key, v})
		}
	}
	if branch != "" {
		steps = append(steps, []string{"checkout", "--quiet", "-b", branch, sha})
	} else {
		steps = append(steps, []string{"checkout", "--quiet", "--detach", sha})
	}
	for _, args := range steps {
		if _, err := c.git(ctx, args...); err != nil {
			_ = os.RemoveAll(path)
			return fmt.Errorf("clone for %s: %w", filepath.Base(path), err)
		}
	}
	return nil
}

// CommitTime is the committer date of sha.
func (r *Repo) CommitTime(ctx context.Context, sha string) (time.Time, error) {
	out, err := r.git(ctx, "log", "-1", "--format=%ct", sha)
	if err != nil {
		return time.Time{}, err
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("commit time of %s: %w", sha, err)
	}
	return time.Unix(sec, 0), nil
}

func (r *Repo) hasRef(ctx context.Context, ref string) (bool, error) {
	_, err := r.stableLocale().git(ctx, "show-ref", "--exists", "--", ref)
	e, ok := errors.AsType[*sh.Error](err)
	if !ok {
		return err == nil, err
	}
	switch e.Code {
	case 1:
		// A loose ref at a parent name rules out a child ref.
		if strings.HasSuffix(strings.TrimSpace(e.Stderr), ": Not a directory") {
			return false, nil
		}
	case 2:
		return false, nil
	case 129:
		return r.verifyRef(ctx, ref)
	}
	return false, err
}

// verifyRef supports Git versions before show-ref --exists.
func (r *Repo) verifyRef(ctx context.Context, ref string) (bool, error) {
	_, err := r.git(ctx, "show-ref", "--verify", "--quiet", "--", ref)
	if sh.Code(err) != 1 {
		return err == nil, err
	}
	// --verify hides broken refs as well as missing ones. Listing exposes
	// broken refs, but a suffix match alone cannot establish presence.
	_, err = r.git(ctx, "show-ref", "--quiet", "--", ref)
	if sh.Code(err) == 1 {
		return false, nil
	}
	return false, err
}

// worktreeFor returns the path of the linked worktree that has branch
// checked out, with symlinks resolved, or "". One whose folder is gone does
// not count: git still lists it until `worktree prune`.
func (r *Repo) worktreeFor(ctx context.Context, branch string) (string, error) {
	out, err := r.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	var path string
	for _, ln := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(ln, "worktree "); ok {
			path = p
		}
		if b, ok := strings.CutPrefix(ln, "branch "); ok && b == "refs/heads/"+branch {
			if wt := resolved(path); wt != resolved(r.Dir) && dirExists(wt) {
				return wt, nil
			}
			return "", nil
		}
	}
	return "", nil
}

// BeadBranches lists the local branches under bead/, by their short names
// (bead/<id>).
func (r *Repo) BeadBranches(ctx context.Context) ([]string, error) {
	out, err := r.git(ctx, "for-each-ref", "--format=%(refname:short)", "refs/heads/bead/")
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// RemoveBranch removes a bead's local and remote branch. Each step tolerates
// the thing already being gone, so it can run twice.
func (r *Repo) RemoveBranch(ctx context.Context, branch string) error {
	var errs []error
	// A linked worktree with the branch checked out, such as one from before
	// runs had workspaces, would keep it from being deleted; so would a
	// registration whose folder is gone.
	if _, err := r.git(ctx, "worktree", "prune"); err != nil {
		errs = append(errs, err)
	}
	if p, err := r.worktreeFor(ctx, branch); err != nil {
		errs = append(errs, err)
	} else if p != "" {
		if _, err := r.git(ctx, "worktree", "remove", "--force", p); err != nil {
			errs = append(errs, err)
		}
	}
	if branch == "" {
		return errors.Join(errs...)
	}
	if local, err := r.hasRef(ctx, "refs/heads/"+branch); err != nil {
		errs = append(errs, err)
	} else if local {
		if _, err := r.git(ctx, "branch", "-D", branch); err != nil {
			errs = append(errs, err)
		}
	}
	if remote, err := r.hasRef(ctx, "refs/remotes/origin/"+branch); err != nil {
		errs = append(errs, err)
	} else if remote {
		// GitHub may have deleted it on merge already; a failure here is not an error.
		_, _ = r.git(ctx, "push", "--quiet", "origin", "--delete", branch)
	}
	return errors.Join(errs...)
}

// resolved is p with symlinks resolved. When p does not exist (a worktree
// whose folder was deleted is still listed by git), its nearest existing
// parent is resolved and the rest joined to it.
func resolved(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if parent := filepath.Dir(p); parent != p {
		return filepath.Join(resolved(parent), filepath.Base(p))
	}
	return p
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// Head returns the sha of a ref.
func (r *Repo) Head(ctx context.Context, ref string) (string, error) {
	return r.git(ctx, "rev-parse", ref)
}

// CheckoutDetached puts a new clone at path with rev checked out, detached,
// replacing any left there. RemoveAll removes it.
func (r *Repo) CheckoutDetached(ctx context.Context, path, rev string) error {
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	return r.clone(ctx, path, rev, "")
}

// PRBase is the commit a PR's diff starts from: where head left base.
func (r *Repo) PRBase(ctx context.Context, head, base string) (string, error) {
	return r.git(ctx, "merge-base", head, base)
}

// Since is the tree a re-review diffs from: the last reviewed head brought up
// to date with what head merged in from base, so the diff to head is only the
// PR's own changes since that review. When that merge conflicts, it is the
// reviewed head itself.
func (r *Repo) Since(ctx context.Context, reviewed, head, base string) (string, error) {
	mb, err := r.git(ctx, "merge-base", head, base)
	if err != nil {
		return "", err
	}
	tree, err := r.git(ctx, "merge-tree", "--write-tree", reviewed, mb)
	if err != nil {
		if sh.Code(err) == 1 {
			return reviewed, nil
		}
		return "", err
	}
	return firstLine(tree), nil
}

// Diff is the patch from a commit or tree to another.
func (r *Repo) Diff(ctx context.Context, from, to string) (string, error) {
	return r.gitRaw(ctx, "diff", "--no-color", from, to)
}

// Changed lists the files that differ between two commits or trees.
func (r *Repo) Changed(ctx context.Context, from, to string) ([]string, error) {
	out, err := r.git(ctx, "diff", "--name-only", from, to)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// Identity is the name and email this repository commits with, or the
// factory's when git has none.
func (r *Repo) Identity(ctx context.Context) (name, email string) {
	name, _ = r.git(ctx, "config", "--get", "user.name")
	email, _ = r.git(ctx, "config", "--get", "user.email")
	if name == "" {
		name = "factory"
	}
	if email == "" {
		email = "factory@localhost"
	}
	return name, email
}
