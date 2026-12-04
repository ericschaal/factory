// Package gitx holds the git operations the dispatcher needs: a clone for
// each run, and the facts the merge line reads (ancestry, clean updates).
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
	env []string // more KEY=value for git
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
	out, err := sh.RunEnv(ctx, r.Dir, r.env, nil, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	return string(out), err
}

// WorktreesDir is where the runs' clones live: ../<repo>.worktrees, next to
// the main checkout.
func (r *Repo) WorktreesDir() string {
	d := filepath.Clean(r.Dir)
	return filepath.Join(filepath.Dir(d), filepath.Base(d)+".worktrees")
}

// WorktreePath is a bead's clone.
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

// PrepareClone makes sure the bead has a clone of its own with branch checked
// out, and returns its path, with symlinks resolved, and whether the clone
// is new. It keeps an existing clone (a retried run keeps its work) unless
// origin/<branch> has moved past it: then a clone with nothing uncommitted
// is replaced by a new one, and one with uncommitted changes, or whose
// branch diverged from origin/<branch>, is an error. A new clone starts at
// the local branch, else origin/<branch>, else origin/<base>.
//
// A run writes its clone's config and hooks, so git never runs in a clone a
// run has had, only in a new one: the clone's branch is read by fetching it
// (git upload-pack runs no hook and follows no dangerous setting of the
// repository it serves), and its files are compared from this repository.
func (r *Repo) PrepareClone(ctx context.Context, bead, branch, base string) (path string, isNew bool, err error) {
	if head, _ := r.git(ctx, "symbolic-ref", "-q", "HEAD"); head == "refs/heads/"+branch {
		return "", false, fmt.Errorf("branch %s is checked out in the main checkout", branch)
	}
	path = r.WorktreePath(bead)
	remote := "origin/" + branch
	hasRemote := r.hasRef(ctx, "refs/remotes/"+remote)
	admin, err := r.worktreeAdmin(ctx, path)
	if err != nil {
		return "", false, err
	}
	switch {
	case admin != "":
		if err := r.retireWorktree(ctx, path, admin); err != nil {
			return "", false, err
		}
	case isClone(path):
		head, err := r.harvest(ctx, path, branch)
		if err != nil {
			return "", false, err
		}
		if !hasRemote {
			return resolved(path), false, nil
		}
		// GitHub may have moved the branch (an update from the base), and a
		// run that builds on a stale branch has its push refused.
		if has, err := r.IsAncestor(ctx, remote, head); err != nil || has {
			return resolved(path), false, err
		}
		if behind, err := r.IsAncestor(ctx, head, remote); err != nil {
			return "", false, err
		} else if !behind {
			return "", false, fmt.Errorf("%s cannot fast-forward to %s: they diverged", path, remote)
		}
		if clean, err := r.cloneClean(ctx, path, head); err != nil {
			return "", false, err
		} else if !clean {
			return "", false, fmt.Errorf("%s cannot fast-forward to %s: it has uncommitted changes", path, remote)
		}
		if err := os.RemoveAll(path); err != nil {
			return "", false, err
		}
	case dirExists(path):
		return "", false, fmt.Errorf("%s exists and is not a clone of %s", path, branch)
	}
	start := "origin/" + base
	switch local := r.hasRef(ctx, "refs/heads/"+branch); {
	case local && hasRemote:
		start = "refs/heads/" + branch
		if has, err := r.IsAncestor(ctx, remote, start); err != nil {
			return "", false, err
		} else if !has {
			if behind, err := r.IsAncestor(ctx, start, remote); err != nil {
				return "", false, err
			} else if !behind {
				return "", false, fmt.Errorf("branch %s cannot fast-forward to %s: they diverged", branch, remote)
			}
			start = remote
		}
	case local:
		start = "refs/heads/" + branch
	case hasRemote:
		start = remote
	}
	if err := r.clone(ctx, path, start, branch); err != nil {
		return "", false, err
	}
	return resolved(path), true, nil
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
	if _, err := r.git(ctx, "init", "--quiet", path); err != nil {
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

// harvest brings branch as the clone at path has it into this repository's
// branch of the same name, and returns its head.
func (r *Repo) harvest(ctx context.Context, path, branch string) (string, error) {
	ref := "refs/heads/" + branch
	if _, err := r.git(ctx, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", path, "+"+ref+":"+ref); err != nil {
		return "", fmt.Errorf("reading %s from %s: %w", branch, path, err)
	}
	return r.Head(ctx, ref)
}

// cloneClean reports whether the files of the clone at path are those of
// commit head, with nothing else that git would list, and no merge is in
// progress. git compares them from this repository, with an index of its
// own, so nothing the clone's .git says is followed.
func (r *Repo) cloneClean(ctx context.Context, path, head string) (bool, error) {
	if _, err := os.Stat(filepath.Join(path, ".git", "MERGE_HEAD")); err == nil {
		return false, nil
	}
	gitDir, err := r.git(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false, err
	}
	tmp, err := os.MkdirTemp("", "factory-index-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	w := &Repo{Dir: path, env: []string{"GIT_DIR=" + gitDir, "GIT_WORK_TREE=" + path, "GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}}
	if _, err := w.git(ctx, "read-tree", head); err != nil {
		return false, err
	}
	// The index is head's tree: what differs from it in the files, and what
	// is in the files and not in it. A submodule has a .git of its own, which
	// git would otherwise follow.
	_, _ = w.git(ctx, "update-index", "-q", "--refresh", "--ignore-submodules")
	changed, err := w.git(ctx, "diff-files", "--name-only", "--ignore-submodules=all")
	if err != nil || changed != "" {
		return false, err
	}
	untracked, err := w.git(ctx, "ls-files", "--others", "--exclude-standard")
	return untracked == "", err
}

// isClone reports whether path is a repository of its own, and
// isLinkedWorktree whether it is a worktree linked to another's: runs had
// those before they had clones.
func isClone(path string) bool { return dirExists(filepath.Join(path, ".git")) }

func isLinkedWorktree(path string) bool {
	st, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil && st.Mode().IsRegular()
}

// worktreeAdmin is this repository's own record (its folder under
// .git/worktrees) of a worktree linked at path, or "" when it has none. What
// path/.git says does not count: a run writes it.
func (r *Repo) worktreeAdmin(ctx context.Context, path string) (string, error) {
	common, err := r.git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	records, err := filepath.Glob(filepath.Join(common, "worktrees", "*", "gitdir"))
	if err != nil {
		return "", err
	}
	for _, rec := range records {
		b, err := os.ReadFile(rec)
		if err != nil {
			continue
		}
		// With worktree.useRelativePaths, the record is relative to its folder.
		gitdir := strings.TrimSpace(string(b))
		if !filepath.IsAbs(gitdir) {
			gitdir = filepath.Join(filepath.Dir(rec), gitdir)
		}
		if resolved(filepath.Dir(gitdir)) == resolved(path) {
			return filepath.Dir(rec), nil
		}
	}
	return "", nil
}

// retireWorktree removes the linked worktree at path, which this repository
// records in admin and whose commits it already has. One with uncommitted
// changes is an error. A run has had the worktree, so git never reads its
// .git: its head and a merge in progress are read from admin. One whose
// folder is gone has nothing left to lose, so only its record is pruned.
func (r *Repo) retireWorktree(ctx context.Context, path, admin string) error {
	if !dirExists(path) {
		_, err := r.git(ctx, "worktree", "prune")
		return err
	}
	b, err := os.ReadFile(filepath.Join(admin, "HEAD"))
	if err != nil {
		return err
	}
	head := strings.TrimSpace(string(b))
	if ref, ok := strings.CutPrefix(head, "ref: "); ok {
		if head, err = r.Head(ctx, ref); err != nil {
			return err
		}
	}
	clean, err := r.cloneClean(ctx, path, head)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(admin, "MERGE_HEAD")); !clean || err == nil {
		return fmt.Errorf("%s is a linked worktree with uncommitted changes: commit or discard them, and the next run replaces it with a clone", path)
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	_, err = r.git(ctx, "worktree", "prune")
	return err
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

// BeadClone is a folder under WorktreesDir that is not a detached checkout.
type BeadClone struct {
	Name   string // its folder's name: the bead id for a bead's clone
	Branch string // the branch checked out, without refs/heads/; "" when the folder has no HEAD
}

// BeadClones lists the folders under WorktreesDir, by what their HEAD files
// say: detached ones (review, refine) are left out, and one with no HEAD (a
// clone whose removal stopped halfway) is listed without a branch.
func (r *Repo) BeadClones() ([]BeadClone, error) {
	entries, err := os.ReadDir(r.WorktreesDir())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var out []BeadClone
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(r.WorktreesDir(), e.Name())
		gitDir := filepath.Join(path, ".git")
		if isLinkedWorktree(path) {
			b, _ := os.ReadFile(gitDir)
			gitDir = strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir:"))
			if !filepath.IsAbs(gitDir) {
				gitDir = filepath.Join(path, gitDir)
			}
		}
		head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
		branch, onBranch := strings.CutPrefix(strings.TrimSpace(string(head)), "ref: refs/heads/")
		if err == nil && !onBranch {
			continue
		}
		out = append(out, BeadClone{Name: e.Name(), Branch: branch})
	}
	return out, nil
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

// RemoveBead removes the bead's clone and its local and remote branch. Each
// step tolerates the thing already being gone, so it can run twice.
func (r *Repo) RemoveBead(ctx context.Context, bead, branch string) error {
	var errs []error
	// A linked worktree, from before runs had clones, would keep the branch
	// from being deleted; so would a registration whose folder is gone.
	if _, err := r.git(ctx, "worktree", "prune"); err != nil {
		errs = append(errs, err)
	}
	if p, err := r.worktreeFor(ctx, branch); err == nil && p != "" {
		if _, err := r.git(ctx, "worktree", "remove", "--force", p); err != nil {
			errs = append(errs, err)
		}
	}
	if err := r.RemoveClone(ctx, r.WorktreePath(bead)); err != nil {
		errs = append(errs, err)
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

// ReviewPath is where a review run sees the PR head, detached.
func (r *Repo) ReviewPath(bead string) string {
	return filepath.Join(r.WorktreesDir(), "review-"+bead)
}

// RefinePath is where a refinement round sees the default branch, detached.
// A repo has one round at a time, so it has one path.
func (r *Repo) RefinePath() string {
	return filepath.Join(r.WorktreesDir(), "refine")
}

// CheckoutDetached puts a new clone at path with rev checked out, detached,
// replacing any left there.
func (r *Repo) CheckoutDetached(ctx context.Context, path, rev string) error {
	if err := r.RemoveClone(ctx, path); err != nil {
		return err
	}
	return r.clone(ctx, path, rev, "")
}

// RemoveClone removes a run's folder, a clone or a linked worktree from
// before runs had clones; a missing one is fine.
func (r *Repo) RemoveClone(ctx context.Context, path string) error {
	if isLinkedWorktree(path) {
		_, _ = r.git(ctx, "worktree", "remove", "--force", path)
		_, _ = r.git(ctx, "worktree", "prune")
	}
	return os.RemoveAll(path)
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

// State is what a run left in its clone.
type State struct {
	Head  string // the branch's head
	Clean bool   // nothing uncommitted and no merge in progress
	Ahead int    // commits on the branch that base lacks
}

// CloneState brings branch from the bead's clone into this repository and
// reads its head, whether the clone's files are clean at it, and how far it
// is ahead of base.
func (r *Repo) CloneState(ctx context.Context, bead, branch, base string) (State, error) {
	var s State
	var err error
	path := r.WorktreePath(bead)
	if s.Head, err = r.harvest(ctx, path, branch); err != nil {
		return s, err
	}
	if s.Clean, err = r.cloneClean(ctx, path, s.Head); err != nil {
		return s, err
	}
	n, err := r.git(ctx, "rev-list", "--count", base+".."+s.Head)
	if err != nil {
		return s, err
	}
	fmt.Sscanf(n, "%d", &s.Ahead)
	return s, nil
}

// MergeBase has base merged into the branch in the bead's clone, and reports
// whether the clone was replaced by a new one for it and whether the merge
// stopped on conflicts, which it leaves in place. isNew says the clone was
// made just now. git merges only in a new clone, so one a run has had is
// replaced first, which needs it to have nothing uncommitted; one left
// mid-merge by an interrupted run is kept as it is, and one that has base
// already is left alone.
func (r *Repo) MergeBase(ctx context.Context, bead, branch, base string, isNew bool) (replaced, conflicts bool, err error) {
	path := r.WorktreePath(bead)
	if _, err := os.Stat(filepath.Join(path, ".git", "MERGE_HEAD")); err == nil && !isNew {
		return false, true, nil
	}
	head, err := r.harvest(ctx, path, branch)
	if err != nil {
		return false, false, err
	}
	if has, err := r.IsAncestor(ctx, base, head); err != nil || has {
		return false, false, err
	}
	if !isNew {
		if clean, err := r.cloneClean(ctx, path, head); err != nil {
			return false, false, err
		} else if !clean {
			return false, false, fmt.Errorf("%s has uncommitted changes, so %s cannot be merged into it", path, base)
		}
		if err := os.RemoveAll(path); err != nil {
			return false, false, err
		}
		if err := r.clone(ctx, path, head, branch); err != nil {
			return false, false, err
		}
		replaced = true
	}
	w := &Repo{Dir: path}
	_, err = w.git(ctx, "merge", "--no-edit", base)
	if err == nil {
		return replaced, false, nil
	}
	if _, merging := w.git(ctx, "rev-parse", "-q", "--verify", "MERGE_HEAD"); merging == nil {
		return replaced, true, nil
	}
	return replaced, false, err
}

// Push pushes this repository's branch to origin, never forced. A rejection
// (the remote has commits the branch lacks) is an error.
func (r *Repo) Push(ctx context.Context, branch string) error {
	ref := "refs/heads/" + branch
	_, err := r.git(ctx, "push", "--quiet", "origin", ref+":"+ref)
	return err
}
