package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/sh"
)

// MirrorReviewRefs is where this repository stages a head a review run
// clones from the mirror, as refs/factory/review/<bead>: SyncMirror carries
// it to the mirror's refs/heads/factory/review/<bead>, a branch a clone of the
// mirror can check out.
const MirrorReviewRefs = "refs/factory/review/"

// SyncMirror makes the bare repository at mirror, creating it if need be, hold
// origin's branches as this repository last fetched them, as its own branches,
// and the heads staged under MirrorReviewRefs; anything else in it is pruned.
// The mirror is what runs clone, so no credentials are needed in them, nor
// here: it is fetched from this repository, not from origin.
func (r *Repo) SyncMirror(ctx context.Context, mirror string) error {
	if !filepath.IsAbs(mirror) {
		return fmt.Errorf("mirror %s: not an absolute path", mirror)
	}
	format, err := r.git(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	m := &Repo{Dir: mirror}
	// A mirror made with another object format than this repository's
	// cannot fetch from it; it holds nothing but what it fetched, so it is
	// made again.
	if dirExists(mirror) {
		if got, err := m.git(ctx, "rev-parse", "--show-object-format"); err != nil || got != format {
			if err := os.RemoveAll(mirror); err != nil {
				return err
			}
		}
	}
	if !dirExists(mirror) {
		if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(filepath.Dir(mirror), "."+filepath.Base(mirror)+"-")
		if err != nil {
			return err
		}
		if _, err := r.git(ctx, "init", "--quiet", "--bare", "--object-format="+format, tmp); err != nil {
			os.RemoveAll(tmp)
			return err
		}
		if err := os.Rename(tmp, mirror); err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	_, err = m.git(ctx, "fetch", "--quiet", "--prune", "--no-tags", resolved(r.Dir),
		"+refs/remotes/origin/*:refs/heads/*", "^refs/remotes/origin/HEAD",
		"+"+MirrorReviewRefs+"*:refs/heads/factory/review/*")
	return err
}

// ReviewBranch is the branch of the mirror that SyncMirror makes from the
// head staged for bead's review.
func ReviewBranch(bead string) string { return "factory/review/" + bead }

// UpdateRef points ref at sha.
func (r *Repo) UpdateRef(ctx context.Context, ref, sha string) error {
	_, err := r.git(ctx, "update-ref", ref, sha+"^{commit}")
	return err
}

// DeleteRef deletes ref; one already gone is fine.
func (r *Repo) DeleteRef(ctx context.Context, ref string) error {
	if !r.hasRef(ctx, ref) {
		return nil
	}
	_, err := r.git(ctx, "update-ref", "-d", ref)
	return err
}

// ErrNonFastForward means Git refused a push because the remote branch has
// commits the local revision lacks.
var ErrNonFastForward = errors.New("non-fast-forward push")

// PushRef pushes rev to origin's branch without forcing the update.
func (r *Repo) PushRef(ctx context.Context, rev, branch string) error {
	// Git's porcelain flags and separators are stable, but the reason text
	// can be translated.
	stable := *r
	stable.env = append(slices.Clone(r.env), "LC_ALL=C")
	out, err := stable.gitRaw(ctx, "push", "--porcelain", "origin", rev+":refs/heads/"+branch)
	if err != nil {
		for line := range strings.Lines(out) {
			status, ok := strings.CutPrefix(strings.TrimSpace(line), "!\t")
			if !ok {
				continue
			}
			_, reason, _ := strings.Cut(status, "\t")
			if reason == "[rejected] (non-fast-forward)" || reason == "[rejected] (fetch first)" {
				return fmt.Errorf("%w: %w", ErrNonFastForward, err)
			}
		}
	}
	return err
}

// Show returns the file at path in rev, and whether rev has it.
func (r *Repo) Show(ctx context.Context, rev, path string) (string, bool, error) {
	found, err := r.PathExists(ctx, rev, path)
	if err != nil || !found {
		return "", false, err
	}
	out, err := r.gitRaw(ctx, "cat-file", "blob", rev+":"+filepath.ToSlash(filepath.Clean(path)))
	return out, err == nil, err
}

// PathExists reports whether rev has a file or directory at a path relative
// to the repository's root. A missing path is a successful empty listing.
func (r *Repo) PathExists(ctx context.Context, rev, path string) (bool, error) {
	if path == "" || filepath.IsAbs(path) {
		return false, nil
	}
	path = filepath.Clean(path)
	if path == "." || path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) {
		return false, nil
	}
	out, err := r.gitRaw(ctx, "--literal-pathspecs", "ls-tree", "-z", "--full-tree", "--end-of-options", rev, "--", filepath.ToSlash(path))
	if err != nil {
		return false, fmt.Errorf("lookup %q at %s: %w", path, rev, err)
	}
	return out != "", nil
}

// Touched lists the files that differ between two commits, a rename as both
// its paths.
func (r *Repo) Touched(ctx context.Context, from, to string) ([]string, error) {
	// -z: without it git quotes a name with unusual bytes, which would then
	// not start with the folder it is in.
	out, err := r.gitRaw(ctx, "-c", "core.quotePath=false", "diff", "-z", "--name-only", "--no-renames", from, to)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(out, "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// Archive writes the tree of rev into dir, which must be empty.
func (r *Repo) Archive(ctx context.Context, rev, dir string) error {
	tar := filepath.Join(dir, ".archive.tar")
	if _, err := r.git(ctx, "archive", "--format=tar", "-o", tar, rev); err != nil {
		return err
	}
	defer os.Remove(tar)
	_, err := sh.Run(ctx, dir, nil, "tar", "-xf", tar)
	return err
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
