package gitx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ericschaal/factory/internal/sh"
)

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
