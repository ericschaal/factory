package gitx

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestPushRef(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	host, origin := hostWithOrigin(t)
	r := &Repo{Dir: host}
	base := run(t, host, "rev-parse", "origin/main")
	run(t, host, "checkout", "--quiet", "-b", "work")
	next := commit(t, host, "work", map[string]string{"w.txt": "w\n"})
	run(t, host, "checkout", "--quiet", "main")
	if err := r.UpdateRef(ctx, "refs/factory/b-1", next); err != nil {
		t.Fatal(err)
	}
	if err := r.PushRef(ctx, "refs/factory/b-1", "bead/b-1"); err != nil {
		t.Fatal(err)
	}
	if got := run(t, origin, "rev-parse", "refs/heads/bead/b-1"); got != next {
		t.Errorf("origin bead/b-1 at %s, want %s", got, next)
	}
	// Never forced: a ref behind the branch is refused.
	if err := r.UpdateRef(ctx, "refs/factory/b-1", base); err != nil {
		t.Fatal(err)
	}
	if err := r.PushRef(ctx, "refs/factory/b-1", "bead/b-1"); !errors.Is(err, ErrNonFastForward) {
		t.Errorf("push that rewinds the branch: %v, want ErrNonFastForward", err)
	}
	run(t, host, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	if err := r.PushRef(ctx, "refs/factory/b-1", "bead/b-1"); err == nil || errors.Is(err, ErrNonFastForward) {
		t.Errorf("push to an unreachable repo: %v, want a transport error", err)
	}
}
