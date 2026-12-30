package gitx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
