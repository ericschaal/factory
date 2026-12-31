package gitx

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// UpdateRef points ref at sha.
func (r *Repo) UpdateRef(ctx context.Context, ref, sha string) error {
	_, err := r.git(ctx, "update-ref", ref, sha+"^{commit}")
	return err
}

// DeleteRef deletes ref; one already gone is fine.
func (r *Repo) DeleteRef(ctx context.Context, ref string) error {
	found, err := r.hasRef(ctx, ref)
	if err != nil || !found {
		return err
	}
	_, err = r.git(ctx, "update-ref", "-d", ref)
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
