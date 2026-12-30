package gitx

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func refs(t *testing.T, dir string) []string {
	t.Helper()
	out := run(t, dir, "for-each-ref", "--format=%(refname)")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func TestSyncMirror(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	host, _ := hostWithOrigin(t)
	r := &Repo{Dir: host}
	mirror := filepath.Join(t.TempDir(), "mirrors", "repo")
	if err := r.SyncMirror(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	if got, want := refs(t, mirror), []string{"refs/heads/feature", "refs/heads/main"}; !slices.Equal(got, want) {
		t.Errorf("mirror refs %v, want %v", got, want)
	}
	if got, want := run(t, mirror, "rev-parse", "refs/heads/feature"), run(t, host, "rev-parse", "origin/feature"); got != want {
		t.Errorf("mirror feature at %s, want %s", got, want)
	}

	// A head staged for a review shows up as a branch; a branch deleted on
	// origin, and an unstaged review head, are pruned.
	head := run(t, host, "rev-parse", "origin/feature")
	if err := r.UpdateRef(ctx, MirrorReviewRefs+"b-1", head); err != nil {
		t.Fatal(err)
	}
	run(t, host, "push", "--quiet", "origin", "--delete", "feature")
	run(t, host, "fetch", "--quiet", "--prune", "origin")
	if err := r.SyncMirror(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	if got, want := refs(t, mirror), []string{"refs/heads/" + ReviewBranch("b-1"), "refs/heads/main"}; !slices.Equal(got, want) {
		t.Errorf("mirror refs %v, want %v", got, want)
	}
	if err := r.DeleteRef(ctx, MirrorReviewRefs+"b-1"); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteRef(ctx, MirrorReviewRefs+"b-1"); err != nil {
		t.Errorf("deleting a ref twice: %v", err)
	}
	if err := r.SyncMirror(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	if got := refs(t, mirror); !slices.Equal(got, []string{"refs/heads/main"}) {
		t.Errorf("mirror refs %v, want only main", got)
	}
	if err := r.SyncMirror(ctx, "rel/mirror"); err == nil {
		t.Error("a relative mirror path was taken")
	}
}

func TestSyncMirrorObjectFormat(t *testing.T) {
	needGit(t)
	ctx := context.Background()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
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

			// A mirror left with the other format is made again.
			other := map[string]string{"sha1": "sha256", "sha256": "sha1"}[format]
			mirror := filepath.Join(t.TempDir(), "mirrors", "repo")
			run(t, t.TempDir(), "init", "--quiet", "--bare", "--object-format="+other, mirror)
			if err := r.SyncMirror(ctx, mirror); err != nil {
				t.Fatal(err)
			}
			if got := run(t, mirror, "rev-parse", "--show-object-format"); got != format {
				t.Errorf("mirror object format %s, want %s", got, format)
			}
			if got, want := run(t, mirror, "rev-parse", "refs/heads/main"), run(t, host, "rev-parse", "origin/main"); got != want {
				t.Errorf("mirror main at %s, want %s", got, want)
			}
			// A mirror of the right format is kept.
			run(t, mirror, "config", "factory.kept", "yes")
			if err := r.SyncMirror(ctx, mirror); err != nil {
				t.Fatal(err)
			}
			if got := run(t, mirror, "config", "factory.kept"); got != "yes" {
				t.Errorf("a mirror of the right format was made again")
			}
		})
	}
}
