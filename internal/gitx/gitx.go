// Package gitx holds the git operations the dispatcher needs: worktrees for
// runs, and the facts the merge line reads (ancestry, clean updates).
package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ericschaal/factory/internal/sh"
)

// Repo is a main checkout.
type Repo struct {
	Dir string
}

func (r *Repo) git(ctx context.Context, args ...string) (string, error) {
	out, err := sh.Run(ctx, r.Dir, nil, "git", args...)
	return strings.TrimSpace(string(out)), err
}

// WorktreesDir is where bead worktrees live: ../<repo>.worktrees, next to the
// main checkout, as implement-bead expects.
func (r *Repo) WorktreesDir() string {
	d := filepath.Clean(r.Dir)
	return filepath.Join(filepath.Dir(d), filepath.Base(d)+".worktrees")
}

// WorktreePath is a bead's worktree.
func (r *Repo) WorktreePath(bead string) string { return filepath.Join(r.WorktreesDir(), bead) }

// Fetch fetches origin.
func (r *Repo) Fetch(ctx context.Context) error {
	_, err := r.git(ctx, "fetch", "--quiet", "--prune", "origin")
	return err
}

// Exists reports whether a commit exists locally.
func (r *Repo) Exists(ctx context.Context, sha string) bool {
	if sha == "" {
		return false
	}
	_, err := r.git(ctx, "cat-file", "-e", sha+"^{commit}")
	return err == nil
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

// PrepareWorktree makes sure the bead's branch is checked out in a worktree and
// returns its path. It reuses an existing worktree for the branch (a retried
// run keeps its work), then a local branch, then the remote branch, and
// otherwise creates branch from origin/<base>.
func (r *Repo) PrepareWorktree(ctx context.Context, bead, branch, base string) (string, error) {
	if p, err := r.worktreeFor(ctx, branch); err != nil {
		return "", err
	} else if p != "" {
		return p, nil
	}
	path := r.WorktreePath(bead)
	if _, err := os.Stat(path); err == nil {
		// A leftover folder that git no longer tracks as a worktree.
		if _, err := r.git(ctx, "worktree", "prune"); err != nil {
			return "", err
		}
		if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
			return "", fmt.Errorf("%s exists and is not a worktree of %s", path, branch)
		}
	}
	if err := os.MkdirAll(r.WorktreesDir(), 0o755); err != nil {
		return "", err
	}
	switch {
	case r.hasRef(ctx, "refs/heads/"+branch):
		_, err := r.git(ctx, "worktree", "add", path, branch)
		return path, err
	case r.hasRef(ctx, "refs/remotes/origin/"+branch):
		_, err := r.git(ctx, "worktree", "add", "-b", branch, path, "origin/"+branch)
		return path, err
	default:
		_, err := r.git(ctx, "worktree", "add", "-b", branch, path, "origin/"+base)
		return path, err
	}
}

func (r *Repo) hasRef(ctx context.Context, ref string) bool {
	_, err := r.git(ctx, "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

// worktreeFor returns the path of the worktree that has branch checked out.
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
			if filepath.Clean(path) == filepath.Clean(r.Dir) {
				return "", fmt.Errorf("branch %s is checked out in the main checkout", branch)
			}
			return path, nil
		}
	}
	return "", nil
}

// RemoveBead removes the bead's worktree and its local and remote branch. Each
// step tolerates the thing already being gone, so it can run twice.
func (r *Repo) RemoveBead(ctx context.Context, bead, branch string) error {
	var errs []error
	if p, err := r.worktreeFor(ctx, branch); err == nil && p != "" {
		if _, err := r.git(ctx, "worktree", "remove", "--force", p); err != nil {
			errs = append(errs, err)
		}
	}
	if p := r.WorktreePath(bead); dirExists(p) {
		if _, err := r.git(ctx, "worktree", "remove", "--force", p); err != nil {
			errs = append(errs, err)
		}
	}
	if branch != "" && r.hasRef(ctx, "refs/heads/"+branch) {
		if _, err := r.git(ctx, "branch", "-D", branch); err != nil {
			errs = append(errs, err)
		}
	}
	if branch != "" && r.hasRef(ctx, "refs/remotes/origin/"+branch) {
		// GitHub may have deleted it on merge already; a failure here is not an error.
		_, _ = r.git(ctx, "push", "--quiet", "origin", "--delete", branch)
	}
	return errors.Join(errs...)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// Head returns the sha of a ref.
func (r *Repo) Head(ctx context.Context, ref string) (string, error) {
	return r.git(ctx, "rev-parse", ref)
}
