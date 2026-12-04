package container

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/sh"
)

// testImage is a small image with git, set up as the factory's images are
// for what the steps need: user agent (uid 1000), /work owned by it, and any
// mirror owner trusted.
const testImage = "factory-itest-git"

const testDockerfile = `FROM alpine:3.22
RUN apk add --no-cache git \
 && adduser -D -u 1000 agent \
 && git config --system safe.directory '*' \
 && mkdir /work && chown agent:agent /work
USER agent
`

// needDocker skips the test under -short, or when there is no docker daemon
// to talk to.
func needDocker(t *testing.T) Docker {
	t.Helper()
	if testing.Short() {
		t.Skip("docker test skipped under -short")
	}
	for _, bin := range []string{"docker", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH", bin)
		}
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker info fails: no daemon")
	}
	return Docker{}
}

// gitIn runs git in dir, failing the test on error.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// sharedDir returns an empty host folder the docker daemon can bind-mount:
// a temporary folder, or, where the daemon runs in a VM that does not share
// it (Colima shares the home folder), one under the user's cache folder.
func sharedDir(t *testing.T, d Docker) string {
	t.Helper()
	visible := func(dir string) bool {
		if err := os.WriteFile(filepath.Join(dir, "probe"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(filepath.Join(dir, "probe"))
		return d.Run(context.Background(), "run", "--rm", "--network", "none",
			"--mount", "type=bind,src="+dir+",dst=/m,readonly",
			"--entrypoint", "test", testImage, "-f", "/m/probe") == nil
	}
	if dir := t.TempDir(); visible(dir) {
		return dir
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Skip("no folder the docker daemon can mount")
	}
	dir, err := os.MkdirTemp(cache, "factory-itest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if !visible(dir) {
		t.Skip("no folder the docker daemon can mount")
	}
	return dir
}

// TestRunSteps runs a run's steps for real: clone a mirror into a volume,
// commit as the agent would, read the state, bundle the branch to a host
// file and fetch it into the host repo.
func TestRunSteps(t *testing.T) {
	d := needDocker(t)
	ctx := context.Background()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	build := t.TempDir()
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(testDockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.Build(ctx, testImage, filepath.Join(build, "Dockerfile"), build, nil, ""); err != nil {
		t.Fatal(err)
	}

	host := filepath.Join(t.TempDir(), "host")
	gitIn(t, filepath.Dir(host), "init", "--quiet", "-b", "main", host)
	gitIn(t, host, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "--allow-empty", "-m", "base")
	base := gitIn(t, host, "rev-parse", "HEAD")
	mirror := filepath.Join(sharedDir(t, d), "repo.git")
	gitIn(t, host, "clone", "--quiet", "--mirror", host, mirror)

	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	id := "itest-" + hex.EncodeToString(b)
	agent := Name(id) + "-agent"
	t.Cleanup(func() {
		for _, s := range []string{"clone", "clean", "bundle", "agent"} {
			if err := d.Remove(context.Background(), Name(id)+"-"+s); err != nil {
				t.Error(err)
			}
		}
		if err := d.VolumeRemove(context.Background(), Volume(id)); err != nil {
			t.Error(err)
		}
	})
	if err := d.VolumeCreate(ctx, Volume(id)); err != nil {
		t.Fatal(err)
	}
	s := Step{RunID: id, Image: testImage, Limits: Limits{CPUs: 1, Memory: "256m", PIDs: 128}, Deadline: time.Minute}

	clone, err := CloneArgs(s, mirror, "bead/x", "main")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second finds the clone and keeps it
		if err := d.Run(ctx, clone...); err != nil {
			t.Fatal(err)
		}
	}
	bundleArgs, err := BundleArgs(s, "bead/x", base)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "run.bundle")
	if err := d.OutputFile(ctx, file, bundleArgs...); sh.Code(err) != BundleNoCommits {
		t.Fatalf("bundle with no commits: %v, want exit %d", err, BundleNoCommits)
	}

	// The agent commits, tags, and leaves a file uncommitted.
	work := `set -e; cd /work/repo
git config user.name a; git config user.email a@a
echo work > f; git add f; git commit --quiet -m work
git tag v9.9.9; git tag -a -m evil bead/x HEAD~1
echo junk > untracked`
	if err := d.Run(ctx, "run", "--rm", "--name", agent, "--network", "none",
		"--mount", "type=volume,src="+Volume(id)+",dst=/work",
		"--entrypoint", "sh", testImage, "-c", work); err != nil {
		t.Fatal(err)
	}

	cleanArgs, err := CleanArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.Output(ctx, cleanArgs...)
	if err != nil {
		t.Fatal(err)
	}
	if clean, err := ParseClean(out); err != nil || clean {
		t.Errorf("clean = %v, %v; want false", clean, err)
	}

	if err := d.OutputFile(ctx, file, bundleArgs...); err != nil {
		t.Fatal(err)
	}
	if err := d.OutputFile(ctx, file, bundleArgs...); err == nil {
		t.Error("OutputFile wrote over an existing file")
	}

	// FetchBundle keeps only PATH and HOME, so the user's git config stays
	// out through HOME; docker is done with it.
	t.Setenv("HOME", t.TempDir())
	ref := "refs/factory/run/" + id
	repo := &gitx.Repo{Dir: host}
	if err := repo.FetchBundle(ctx, file, "bead/x", ref); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.Ahead(ctx, base, ref); err != nil || n != 1 {
		t.Errorf("%s is %d past base (%v), want 1", ref, n, err)
	}
	if tags := gitIn(t, host, "tag", "--list"); tags != "" {
		t.Errorf("tags arrived: %q", tags)
	}
}
