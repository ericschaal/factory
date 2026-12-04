// Package gitx holds the git operations the dispatcher needs: worktrees for
// runs, and the facts the merge line reads (ancestry, clean updates).
package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/sh"
)

// Repo is a main checkout.
type Repo struct {
	Dir string
}

func (r *Repo) git(ctx context.Context, args ...string) (string, error) {
	out, err := r.gitRaw(ctx, args...)
	return strings.TrimSpace(out), err
}

// gitRaw runs git in r.Dir with the repository's hooks turned off, and returns
// its output untrimmed. Every git command in this package goes through it:
// the dispatcher runs them unsandboxed with the lead's credentials, and a
// repo whose core.hooksPath points at a tracked folder lets a run write the
// hooks they would otherwise execute (pre-push, post-merge, post-checkout).
func (r *Repo) gitRaw(ctx context.Context, args ...string) (string, error) {
	out, err := sh.Run(ctx, r.Dir, nil, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	return string(out), err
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
// returns its path, with symlinks resolved as git lists it, so a created and a
// reused worktree come back as the same string. It reuses an existing worktree for the branch (a retried
// run keeps its work), then a local branch, then the remote branch, and
// otherwise creates branch from origin/<base>. It then fast-forwards the
// branch to origin/<branch>; a branch that diverged from it is an error.
func (r *Repo) PrepareWorktree(ctx context.Context, bead, branch, base string) (string, error) {
	path, err := r.prepareWorktree(ctx, bead, branch, base)
	if err != nil {
		return "", err
	}
	// GitHub may have moved the branch (an update from the base), and a run
	// that builds on a stale branch has its push refused.
	// Skipped when the branch already has it, so a worktree left mid-merge
	// by an interrupted run is kept as it is.
	remote := "origin/" + branch
	if !r.hasRef(ctx, "refs/remotes/"+remote) {
		return path, nil
	}
	wt := &Repo{Dir: path}
	if has, err := wt.IsAncestor(ctx, remote, "HEAD"); err != nil || has {
		return path, err
	}
	if _, err := wt.git(ctx, "merge", "--ff-only", "--quiet", remote); err != nil {
		return "", fmt.Errorf("%s cannot fast-forward to %s: %v", path, remote, err)
	}
	return path, nil
}

func (r *Repo) prepareWorktree(ctx context.Context, bead, branch, base string) (string, error) {
	if p, err := r.worktreeFor(ctx, branch); err != nil {
		return "", err
	} else if p != "" {
		return p, nil
	}
	// Drop registrations whose folder is gone: they would keep the branch
	// checked out and the path taken, so `worktree add` would refuse both.
	if _, err := r.git(ctx, "worktree", "prune"); err != nil {
		return "", err
	}
	path := r.WorktreePath(bead)
	if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
		return "", fmt.Errorf("%s exists and is not a worktree of %s", path, branch)
	}
	if err := os.MkdirAll(r.WorktreesDir(), 0o755); err != nil {
		return "", err
	}
	var err error
	switch {
	case r.hasRef(ctx, "refs/heads/"+branch):
		_, err = r.git(ctx, "worktree", "add", path, branch)
	case r.hasRef(ctx, "refs/remotes/origin/"+branch):
		_, err = r.git(ctx, "worktree", "add", "-b", branch, path, "origin/"+branch)
	default:
		_, err = r.git(ctx, "worktree", "add", "-b", branch, path, "origin/"+base)
	}
	if err != nil {
		return "", err
	}
	return resolved(path), nil
}

// CommitTime is the committer date of sha.
func (r *Repo) CommitTime(ctx context.Context, sha string) (time.Time, error) {
	out, err := r.git(ctx, "log", "-1", "--format=%ct", sha)
	if err != nil {
		return time.Time{}, err
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("commit time of %s: %v", sha, err)
	}
	return time.Unix(sec, 0), nil
}

func (r *Repo) hasRef(ctx context.Context, ref string) bool {
	_, err := r.git(ctx, "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

// worktreeFor returns the path of the worktree that has branch checked out,
// with symlinks resolved. A worktree whose folder is gone does not count:
// git still lists it until `worktree prune`.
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
			wt := resolved(path)
			if wt == resolved(r.Dir) {
				return "", fmt.Errorf("branch %s is checked out in the main checkout", branch)
			}
			if !dirExists(wt) {
				return "", nil
			}
			return wt, nil
		}
	}
	return "", nil
}

// Worktree is a worktree registered under WorktreesDir with a branch checked
// out.
type Worktree struct {
	Name   string // its folder's name: the bead id for a bead's worktree
	Branch string // the branch checked out, without refs/heads/
}

// BranchWorktrees lists the worktrees registered under WorktreesDir that have
// a branch checked out, as git lists them: detached ones (review, refine) are
// left out, and one whose folder is gone is listed until `worktree prune`.
func (r *Repo) BranchWorktrees(ctx context.Context) ([]Worktree, error) {
	out, err := r.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	dir := resolved(r.WorktreesDir())
	var wts []Worktree
	var path string
	for _, ln := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(ln, "worktree "); ok {
			path = p
		}
		b, ok := strings.CutPrefix(ln, "branch refs/heads/")
		if !ok || resolved(filepath.Dir(path)) != dir {
			continue
		}
		wts = append(wts, Worktree{Name: filepath.Base(path), Branch: b})
	}
	return wts, nil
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

// RemoveBead removes the bead's worktree and its local and remote branch. Each
// step tolerates the thing already being gone, so it can run twice.
func (r *Repo) RemoveBead(ctx context.Context, bead, branch string) error {
	var errs []error
	// A registration whose folder is gone would keep the branch from being
	// deleted, and worktreeFor skips it.
	if _, err := r.git(ctx, "worktree", "prune"); err != nil {
		errs = append(errs, err)
	}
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

// resolved is p with symlinks resolved, or cleaned when it cannot be resolved
// (a worktree whose folder was deleted is still listed by git).
func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// Head returns the sha of a ref.
func (r *Repo) Head(ctx context.Context, ref string) (string, error) {
	return r.git(ctx, "rev-parse", ref)
}

// ReviewPath is where a review run sees the PR head, detached.
func (r *Repo) ReviewPath(bead string) string {
	return filepath.Join(r.WorktreesDir(), "review-"+bead)
}

// RefinePath is where a refinement round sees the default branch, detached.
// A repo has one round at a time, so it has one path.
func (r *Repo) RefinePath() string {
	return filepath.Join(r.WorktreesDir(), "refine")
}

// CheckoutDetached puts a fresh detached worktree of sha at path, replacing
// any left there.
func (r *Repo) CheckoutDetached(ctx context.Context, path, sha string) error {
	r.RemoveWorktree(ctx, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	_, err := r.git(ctx, "worktree", "add", "--detach", "--force", path, sha)
	return err
}

// RemoveWorktree removes a worktree and its folder; a missing one is fine.
func (r *Repo) RemoveWorktree(ctx context.Context, path string) {
	if dirExists(path) {
		_, _ = r.git(ctx, "worktree", "remove", "--force", path)
		_ = os.RemoveAll(path)
	}
	_, _ = r.git(ctx, "worktree", "prune")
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

// BranchPaths lists every path head adds, changes or deletes since it left
// base. A rename counts as both its paths, and no name is quoted.
func (r *Repo) BranchPaths(ctx context.Context, base, head string) ([]string, error) {
	out, err := r.gitRaw(ctx, "diff", "--name-only", "--no-renames", "-z", base+"..."+head)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(c rune) bool { return c == 0 }), nil
}

// State is what a worktree's git says after a run.
type State struct {
	Head  string // HEAD sha
	Clean bool   // nothing uncommitted and no merge in progress
	Ahead int    // commits on HEAD that base lacks
}

// WorktreeState reads a worktree's head, whether it is clean, and how far it
// is ahead of base.
func (r *Repo) WorktreeState(ctx context.Context, dir, base string) (State, error) {
	w := &Repo{Dir: dir}
	var s State
	var err error
	if s.Head, err = w.git(ctx, "rev-parse", "HEAD"); err != nil {
		return s, err
	}
	status, err := w.git(ctx, "status", "--porcelain")
	if err != nil {
		return s, err
	}
	_, merging := w.git(ctx, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	s.Clean = status == "" && merging != nil
	n, err := w.git(ctx, "rev-list", "--count", base+"..HEAD")
	if err != nil {
		return s, err
	}
	fmt.Sscanf(n, "%d", &s.Ahead)
	return s, nil
}

// MergeBase starts merging base into the worktree's branch. It reports
// whether the merge stopped on conflicts, which it leaves in place.
func (r *Repo) MergeBase(ctx context.Context, dir, base string) (conflicts bool, err error) {
	w := &Repo{Dir: dir}
	_, err = w.git(ctx, "merge", "--no-edit", base)
	if err == nil {
		return false, nil
	}
	if _, merging := w.git(ctx, "rev-parse", "-q", "--verify", "MERGE_HEAD"); merging == nil {
		return true, nil
	}
	return false, err
}

// Push pushes the worktree's HEAD to branch on origin, never forced. A
// rejection (the remote has commits HEAD lacks) is an error.
func (r *Repo) Push(ctx context.Context, dir, branch string) error {
	_, err := (&Repo{Dir: dir}).git(ctx, "push", "--quiet", "--set-upstream", "origin", "HEAD:refs/heads/"+branch)
	return err
}
