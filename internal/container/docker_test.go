package container

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/gitx"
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
func needDocker(t *testing.T) Docker { //nolint:unparam // the caller takes its client from the check that skips without one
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
	if _, err := d.Build(ctx, testImage, filepath.Join(build, "Dockerfile"), build, nil, ""); err != nil {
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
	if err := d.VolumeCreate(ctx, Volume(id), ""); err != nil {
		t.Fatal(err)
	}
	s := Step{RunID: id, Image: testImage, Limits: Limits{CPUs: 1, Memory: "256m", PIDs: 128}, Deadline: time.Minute}

	clone, err := CloneArgs(s, mirror, "bead/x", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} { // the second finds the clone and keeps it
		out, err := d.Output(ctx, clone...)
		if err != nil {
			t.Fatal(err)
		}
		if made, err := ParseClone(out); err != nil || made != want {
			t.Errorf("clone made %v, %v; want %v", made, err, want)
		}
	}
	bundleArgs, err := BundleArgs(s, "bead/x", base)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "run.bundle")
	if err := d.OutputFile(ctx, file, bundleArgs...); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); !bytes.Equal(b, []byte("no commits "+base+"\n")) {
		t.Fatalf("bundle with no commits wrote %q", b)
	}
	os.Remove(file)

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

// TestSeedAndInput seeds agy's home in a run volume from a sign-in volume,
// delivers an input file, and checks that the agent, as user agent, reads
// both and can write its home through the subpath mount.
func TestSeedAndInput(t *testing.T) {
	d := needDocker(t)
	ctx := context.Background()
	build := t.TempDir()
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(testDockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Build(ctx, testImage, filepath.Join(build, "Dockerfile"), build, nil, ""); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	id := "itest-" + hex.EncodeToString(b)
	auth := "factory-itest-auth-" + hex.EncodeToString(b)
	t.Cleanup(func() {
		for _, s := range []string{"seed", "input", "agent"} {
			if err := d.Remove(context.Background(), Name(id)+"-"+s); err != nil {
				t.Error(err)
			}
		}
		for _, v := range []string{Volume(id), auth} {
			if err := d.VolumeRemove(context.Background(), v); err != nil {
				t.Error(err)
			}
		}
	})
	if ok, err := d.VolumeExists(ctx, auth); ok || err != nil {
		t.Fatalf("VolumeExists before it is made = %v, %v", ok, err)
	}
	if err := d.VolumeCreate(ctx, auth, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.VolumeExists(ctx, auth); !ok || err != nil {
		t.Fatalf("VolumeExists = %v, %v", ok, err)
	}
	s := Step{RunID: id, Image: testImage, Limits: Limits{CPUs: 1, Memory: "256m", PIDs: 128}, Deadline: time.Minute}
	seed, err := SeedArgs(s, auth)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Run(ctx, seed...); err == nil || !strings.Contains(err.Error(), "sign-in volume is empty") {
		t.Fatalf("seed from an empty sign-in: %v", err)
	}
	// signIn writes a sign-in as one made in another image leaves it: files
	// of another user, the token readable by it alone.
	signIn := func(token string) {
		t.Helper()
		if err := d.Run(ctx, "run", "--rm", "--network", "none", "--user", "0", "--mount", "type=volume,src="+auth+",dst=/a",
			"--entrypoint", "sh", testImage, "-c", "echo "+token+" > /a/token && chmod 600 /a/token && chown -R 1001:1001 /a"); err != nil {
			t.Fatal(err)
		}
	}
	signIn("signed-in")
	for range 2 { // the second finds the home and keeps it
		if err := d.Run(ctx, seed...); err != nil {
			t.Fatal(err)
		}
	}
	input, err := InputArgs(s, "brief.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"old brief\n", "the brief\n"} { // a later input replaces the file
		if err := d.RunInput(ctx, strings.NewReader(text), input...); err != nil {
			t.Fatal(err)
		}
	}
	home, err := SubpathMount{Volume: Volume(id), Subpath: AgyHome, Target: AgyHomeTarget}.arg()
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.Output(ctx, "run", "--rm", "--name", Name(id)+"-agent", "--network", "none",
		"--mount", "type=volume,src="+Volume(id)+",dst=/work", "--mount", home,
		"--entrypoint", "sh", testImage, "-c",
		"cat "+AgyHomeTarget+"/token "+InputDir+"/brief.md && echo conversation > "+AgyHomeTarget+"/c && ls -A "+InputDir)
	if err != nil {
		t.Fatal(err)
	}
	if want := "signed-in\nthe brief\nbrief.md\n"; string(out) != want {
		t.Errorf("the agent saw %q, want %q", out, want)
	}
	// A later seed brings a new sign-in, and the run keeps its conversation.
	signIn("signed-in-again")
	if err := d.Run(ctx, seed...); err != nil {
		t.Fatal(err)
	}
	out, err = d.Output(ctx, "run", "--rm", "--name", Name(id)+"-agent", "--network", "none", "--mount", home,
		"--entrypoint", "cat", testImage, AgyHomeTarget+"/token", AgyHomeTarget+"/c")
	if err != nil || string(out) != "signed-in-again\nconversation\n" {
		t.Errorf("agy's home after a second seed: %q, %v", out, err)
	}
}

func TestHostEnv(t *testing.T) {
	environ := []string{"PATH=/bin", "HOME=/h", "GH_TOKEN=secret", "DOCKER_CONTEXT=colima-factory", "SSH_AUTH_SOCK=/s", "PATHX=1"}
	keep := []string{"PATH=/bin", "HOME=/h", "DOCKER_CONTEXT=colima-factory"}
	for name, c := range map[string]struct {
		extra []string
		want  []string
		err   string
	}{
		"nothing more":      {want: keep},
		"values for a run":  {extra: []string{"CLAUDE_CONFIG_DIR=/work/.claude-config", "EMPTY="}, want: append(slices.Clone(keep), "CLAUDE_CONFIG_DIR=/work/.claude-config", "EMPTY=")},
		"PATH again":        {extra: []string{"PATH=/evil"}, err: "docker CLI's own"},
		"a docker variable": {extra: []string{"DOCKER_HOST=tcp://x"}, err: "docker CLI's own"},
		"no value":          {extra: []string{"FOO"}, err: "KEY=value"},
		"bad name":          {extra: []string{"A B=1"}, err: "KEY=value"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := HostEnv(environ, c.extra)
			check(t, got, err, c.want, c.err)
		})
	}
}

// pin pins the docker context name for the rest of the test.
func pin(t *testing.T, name string) {
	t.Helper()
	pinned.Store(&name)
	t.Cleanup(func() { pinned.Store(nil) })
}

func TestHostEnvPinned(t *testing.T) {
	for name, c := range map[string]struct {
		environ, want []string
	}{
		"context set":       {environ: []string{"PATH=/bin", "DOCKER_CONTEXT=colima"}, want: []string{"PATH=/bin", "DOCKER_CONTEXT=colima-factory"}},
		"context unset":     {environ: []string{"PATH=/bin"}, want: []string{"PATH=/bin", "DOCKER_CONTEXT=colima-factory"}},
		"DOCKER_HOST":       {environ: []string{"DOCKER_HOST=tcp://x", "DOCKER_CONTEXT=colima"}, want: []string{"DOCKER_HOST=tcp://x", "DOCKER_CONTEXT=colima"}},
		"DOCKER_HOST empty": {environ: []string{"DOCKER_HOST="}, want: []string{"DOCKER_HOST=", "DOCKER_CONTEXT=colima-factory"}},
	} {
		t.Run(name, func(t *testing.T) {
			pin(t, "colima-factory")
			got, err := HostEnv(c.environ, nil)
			check(t, got, err, c.want, "")
		})
	}
}

// TestPinContext runs a stand-in for docker that shows the context in a file
// and records the DOCKER_CONTEXT each other call gets: one made after the
// current context changed still gets the pinned one.
func TestPinContext(t *testing.T) {
	dir := t.TempDir()
	current, seen := filepath.Join(dir, "current"), filepath.Join(dir, "seen")
	bin := filepath.Join(dir, "docker")
	// Like docker, context show names $DOCKER_CONTEXT when it is set.
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"context show\" ]; then if [ -n \"$DOCKER_CONTEXT\" ]; then echo \"$DOCKER_CONTEXT\"; else cat " + current + "; fi; exit 0; fi\nprintf '%s' \"$DOCKER_CONTEXT\" > " + seen + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current, []byte("colima-factory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	t.Cleanup(func() { pinned.Store(nil) })
	d := Docker{Bin: bin}
	ctx := context.Background()
	name, err := PinContext(ctx, d)
	if err != nil || name != "colima-factory" {
		t.Fatalf("PinContext = %q, %v", name, err)
	}
	if err := os.WriteFile(current, []byte("colima\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.Run(ctx, "ps"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(seen); err != nil || string(got) != "colima-factory" {
		t.Errorf("DOCKER_CONTEXT after the switch = %q, %v; want colima-factory", got, err)
	}
	// Doctor names the context it checks with context show through Output.
	if out, err := d.Output(ctx, "context", "show"); err != nil || strings.TrimSpace(string(out)) != "colima-factory" {
		t.Errorf("context show after the switch = %q, %v; want colima-factory", out, err)
	}

	t.Setenv("DOCKER_HOST", "tcp://x")
	pinned.Store(nil)
	if name, err := PinContext(ctx, d); err != nil || name != "" || pinned.Load() != nil {
		t.Errorf("PinContext with DOCKER_HOST = %q, %v; want nothing pinned", name, err)
	}
}

// TestMergeStep merges the base into a run's clone for real: a clean merge,
// one already done, and one that stops on conflicts and stays stopped.
func TestMergeStep(t *testing.T) {
	d := needDocker(t)
	ctx := context.Background()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	build := t.TempDir()
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(testDockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Build(ctx, testImage, filepath.Join(build, "Dockerfile"), build, nil, ""); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(t.TempDir(), "host")
	gitIn(t, filepath.Dir(host), "init", "--quiet", "-b", "main", host)
	commit := func(file, body, msg string) string {
		if err := os.WriteFile(filepath.Join(host, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, host, "add", file)
		gitIn(t, host, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", msg)
		return gitIn(t, host, "rev-parse", "HEAD")
	}
	commit("f", "one\n", "base")
	gitIn(t, host, "branch", "bead/x")
	gitIn(t, host, "branch", "bead/y")
	gitIn(t, host, "checkout", "--quiet", "bead/x")
	commit("x", "x\n", "x")
	gitIn(t, host, "checkout", "--quiet", "bead/y")
	commit("f", "why\n", "y")
	gitIn(t, host, "checkout", "--quiet", "main")
	base := commit("f", "main\n", "main moves")
	mirror := filepath.Join(sharedDir(t, d), "repo.git")
	gitIn(t, host, "clone", "--quiet", "--mirror", host, mirror)

	merge := func(branch string) string {
		b := make([]byte, 4)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		id := "itest-" + hex.EncodeToString(b)
		t.Cleanup(func() {
			for _, s := range []string{"clone", "merge"} {
				_ = d.Remove(context.Background(), Name(id)+"-"+s)
			}
			if err := d.VolumeRemove(context.Background(), Volume(id)); err != nil {
				t.Error(err)
			}
		})
		if err := d.VolumeCreate(ctx, Volume(id), ""); err != nil {
			t.Fatal(err)
		}
		s := Step{RunID: id, Image: testImage, Limits: Limits{CPUs: 1, Memory: "256m", PIDs: 128}, Deadline: time.Minute}
		clone, err := CloneArgs(s, mirror, branch, "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Run(ctx, clone...); err != nil {
			t.Fatal(err)
		}
		args, err := MergeArgs(s, mirror, "main", base, "Factory", "factory@localhost")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for range 2 {
			out, err := d.Output(ctx, args...)
			if err != nil {
				t.Fatal(err)
			}
			r, err := ParseMerge(out)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, r)
		}
		return strings.Join(got, ",")
	}
	if got := merge("bead/x"); got != "clean,uptodate" {
		t.Errorf("bead/x: %s, want clean then uptodate", got)
	}
	if got := merge("bead/y"); got != "conflicts,conflicts" {
		t.Errorf("bead/y: %s, want conflicts twice", got)
	}
}

// TestVolumesAndSweep lists volumes by prefix and removes labelled
// containers, as the dispatcher does with what a stopped one left.
func TestVolumesAndSweep(t *testing.T) {
	d := needDocker(t)
	ctx := context.Background()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	id := "itest-" + hex.EncodeToString(b)
	label := "factory.itest-" + hex.EncodeToString(b)
	t.Cleanup(func() {
		_ = d.Remove(context.Background(), Name(id)+"-sweep")
		_ = d.Remove(context.Background(), Name(id)+"-other")
		_ = d.VolumeRemove(context.Background(), Volume(id))
	})
	if err := d.VolumeCreate(ctx, Volume(id), "/itest/home"); err != nil {
		t.Fatal(err)
	}
	vs, err := d.Volumes(ctx, Volume(id))
	if err != nil || len(vs) != 1 || vs[Volume(id)] != "/itest/home" {
		t.Errorf("Volumes = %v, %v; want %s labelled /itest/home", vs, err, Volume(id))
	}
	if _, err := d.Output(ctx, "create", "--name", Name(id)+"-sweep", "--label", label+"=x", probeImage, "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Output(ctx, "create", "--name", Name(id)+"-other", "--label", label+"=y", probeImage, "true"); err != nil {
		t.Fatal(err)
	}
	names, err := d.RemoveLabeled(ctx, label+"=y")
	if err != nil || !slices.Equal(names, []string{Name(id) + "-other"}) {
		t.Errorf("RemoveLabeled by value = %v, %v", names, err)
	}
	names, err = d.RemoveLabeled(ctx, label)
	if err != nil || !slices.Equal(names, []string{Name(id) + "-sweep"}) {
		t.Errorf("RemoveLabeled = %v, %v", names, err)
	}
	if names, err := d.RemoveLabeled(ctx, label); err != nil || len(names) != 0 {
		t.Errorf("second RemoveLabeled = %v, %v; want none", names, err)
	}
	if _, err := d.RemoveLabeled(ctx, "-x"); err == nil {
		t.Error("RemoveLabeled took an option as its label")
	}
}

// TestPrune runs the prunes against a stand-in for docker that records their
// arguments: build cache past its age and dangling images only, never
// volumes or tagged images.
func TestPrune(t *testing.T) {
	dir := t.TempDir()
	log, bin := filepath.Join(dir, "log"), filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d, ctx := Docker{Bin: bin}, context.Background()
	if err := d.PruneBuildCache(ctx, 168*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := d.PruneDanglingImages(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.PruneBuildCache(ctx, 0); err == nil {
		t.Error("PruneBuildCache kept no cache, want an error")
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"builder prune --force --filter until=168h0m0s", "image prune --force"}
	if !slices.Equal(got, want) {
		t.Fatalf("docker ran %q, want %q", got, want)
	}
	for _, cmd := range got {
		for _, arg := range strings.Fields(cmd) {
			if arg == "volume" || arg == "--all" || arg == "-a" {
				t.Errorf("%q has %s", cmd, arg)
			}
		}
	}
}
