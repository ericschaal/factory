package dispatch

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/pipeline"
)

// fakeWorkspace keeps each workspace in a folder of its own, its volume,
// and plays the container steps with plain git there: what the e2e tests
// run on instead of docker. As in a run volume, the clone is in repo/, the
// inputs in .factory/ and the agent's sessions in sessions/, so a new
// workspace has none of an earlier one's. Its git runs as the steps' does,
// without the clone's hooks or fsmonitor and with no identity in the clone,
// so what a run plants in its clone never runs here either. The bundles it
// writes are real, so the dispatcher's fetch, push and reads of the host
// repo are what they are with docker.
type fakeWorkspace struct {
	root string
	// home labels the volumes it makes, in their volumeMark; List sees only
	// those.
	home string
	mu   sync.Mutex
	// bundles counts the bundles written, by workspace.
	bundles map[string]int
	// signedIn is the providers each workspace was last prepared with.
	signedIn map[string][]string
	// failClone, when set, fails the clone step of workspace id with the
	// error it returns, after the volume is made, as a killed step does.
	failClone func(id string) error
	// failPrepare, when set, fails Prepare of workspace id with the error it
	// returns, as a repo whose image fails to build does.
	failPrepare func(id string) error
}

func newFakeWorkspace(root string) *fakeWorkspace {
	return &fakeWorkspace{root: root, home: "/fake/home", bundles: map[string]int{}}
}

// dir is workspace id's volume.
func (w *fakeWorkspace) dir(id string) string { return filepath.Join(w.root, id) }

func (w *fakeWorkspace) repo(id string) string { return filepath.Join(w.dir(id), "repo") }

// volumeMark marks a folder as a fake workspace's volume, and holds the
// home that labels it.
const volumeMark = ".volume"

// fakeSessions is where a fake agent run in dir, a workspace's clone, keeps
// its sessions, or "" when dir is no workspace's.
func fakeSessions(dir string) string {
	vol := filepath.Dir(dir)
	if _, err := os.Stat(filepath.Join(vol, volumeMark)); err != nil {
		return ""
	}
	return filepath.Join(vol, "sessions")
}

// stepGit runs git in dir as the workspace's steps do.
func stepGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (w *fakeWorkspace) Exists(_ context.Context, id string) (bool, error) {
	_, err := os.Stat(w.dir(id))
	return err == nil, nil
}

func (w *fakeWorkspace) Make(_ context.Context, id string) error {
	return w.makeVolume(id, w.home)
}

// makeVolume makes volume id labelled with home, keeping one that exists.
func (w *fakeWorkspace) makeVolume(id, home string) error {
	if _, err := os.Stat(filepath.Join(w.dir(id), volumeMark)); err == nil {
		return nil
	}
	if err := os.MkdirAll(w.dir(id), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(w.dir(id), volumeMark), []byte(home), 0o644)
}

func (w *fakeWorkspace) Clone(_ context.Context, r *Repo, id, branch, base string) (bool, error) {
	if err := w.makeVolume(id, w.home); err != nil {
		return false, err
	}
	dir := w.repo(id)
	if _, err := os.Stat(dir); err == nil {
		return false, nil
	}
	if w.failClone != nil {
		if err := w.failClone(id); err != nil {
			return false, err
		}
	}
	tmp := filepath.Join(w.dir(id), ".clone")
	_ = os.RemoveAll(tmp)
	if _, err := stepGit(w.dir(id), "clone", "--quiet", "--no-checkout", r.Mirror, tmp); err != nil {
		return false, err
	}
	start := "origin/" + base
	if _, err := stepGit(tmp, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
		start = "origin/" + branch
	}
	if _, err := stepGit(tmp, "checkout", "--quiet", "--no-track", "-B", branch, start); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, dir)
}

func (w *fakeWorkspace) Merge(_ context.Context, r *Repo, id, base, baseCommit, name, email string) (string, error) {
	dir := w.repo(id)
	g := func(args ...string) (string, error) {
		return stepGit(dir, append([]string{"-c", "user.name=" + name, "-c", "user.email=" + email}, args...)...)
	}
	if _, err := g("rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		return container.MergeConflicts, nil
	}
	if _, err := g("fetch", "--quiet", "--no-tags", r.Mirror, "+refs/heads/"+base+":refs/remotes/origin/"+base); err != nil {
		return "", err
	}
	if _, err := g("merge-base", "--is-ancestor", baseCommit, "HEAD"); err == nil {
		return container.MergeUpToDate, nil
	}
	if _, err := g("merge", "--quiet", "--no-edit", baseCommit); err == nil {
		return container.MergeClean, nil
	}
	if _, err := g("rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		return container.MergeConflicts, nil
	}
	return "", fmt.Errorf("merge in %s failed", dir)
}

// PinRules runs the pin-rules step's script in the clone, on the host.
func (w *fakeWorkspace) PinRules(_ context.Context, _ *Repo, id, base string) error {
	cmd := exec.Command("sh", "-c", container.PinRulesScript, "sh", base)
	cmd.Dir = w.repo(id)
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "pinned\n" {
		return fmt.Errorf("pin-rules: %w\n%s", err, out)
	}
	return nil
}

// Prepare delivers the inputs into the volume, as the input step does.
func (w *fakeWorkspace) Prepare(_ context.Context, _ *Repo, id string, providers []string, spec *agent.Spec, inputs []string) error {
	if w.failPrepare != nil {
		if err := w.failPrepare(id); err != nil {
			return err
		}
	}
	for _, f := range inputs {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		dst := w.InputPath(id, f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
	}
	w.mu.Lock()
	if w.signedIn == nil {
		w.signedIn = map[string][]string{}
	}
	w.signedIn[id] = providers
	w.mu.Unlock()
	spec.Dir = w.repo(id)
	return nil
}

func (w *fakeWorkspace) RepoDir(id string) string { return w.repo(id) }

func (w *fakeWorkspace) InputPath(id, file string) string {
	return filepath.Join(w.dir(id), ".factory", filepath.Base(file))
}

func (w *fakeWorkspace) Clean(_ context.Context, _ *Repo, id string) (bool, error) {
	out, err := stepGit(w.repo(id), "status", "--porcelain")
	if err != nil {
		return false, err
	}
	_, merging := stepGit(w.repo(id), "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return out == "" && merging != nil, nil
}

func (w *fakeWorkspace) Bundle(_ context.Context, _ *Repo, id, branch, baseCommit, file string) (bool, string, error) {
	dir := w.repo(id)
	n, err := stepGit(dir, "rev-list", "--count", baseCommit+"..refs/heads/"+branch)
	if err != nil {
		return false, "", err
	}
	if n == "0" {
		at, err := stepGit(dir, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
		return false, at, err
	}
	if _, err := stepGit(dir, "bundle", "create", "--quiet", file, baseCommit+"..refs/heads/"+branch); err != nil {
		return false, "", err
	}
	w.mu.Lock()
	w.bundles[id]++
	w.mu.Unlock()
	return true, "", nil
}

// Remove removes the volume whole or not at all, as docker does: its mark,
// and so its label, goes last.
func (w *fakeWorkspace) Remove(_ context.Context, id string) error {
	entries, err := os.ReadDir(w.dir(id))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != volumeMark {
			if err := os.RemoveAll(filepath.Join(w.dir(id), e.Name())); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(w.dir(id))
}

func (w *fakeWorkspace) List(ctx context.Context, prefix string) ([]string, error) {
	homes, err := w.Homes(ctx)
	if err != nil {
		return nil, err
	}
	return pipeline.OwnWorkspaces(homes, w.home, prefix), nil
}

func (w *fakeWorkspace) Homes(context.Context) (map[string]string, error) {
	entries, err := os.ReadDir(w.root)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	homes := map[string]string{}
	for _, e := range entries {
		if e.IsDir() {
			home, _ := os.ReadFile(filepath.Join(w.dir(e.Name()), volumeMark))
			homes[e.Name()] = string(home)
		}
	}
	return homes, nil
}

func (w *fakeWorkspace) Owner() string { return w.home }

func (w *fakeWorkspace) Sweep(context.Context) error { return os.MkdirAll(w.root, 0o755) }

func (w *fakeWorkspace) exists(id string) bool {
	_, err := os.Stat(w.dir(id))
	return err == nil
}

// The sweep at the start removes its home's review, planning and probe
// workspaces of every repo; it keeps bead workspaces, logs and keeps those of
// repos no longer registered, and never touches another home's workspaces
// or unlabelled ones.
func TestSweepWorkspaces(t *testing.T) {
	ws := newFakeWorkspace(t.TempDir())
	volumes := map[string]string{
		"t.bead.t-1": ws.home, "t.review.t-1": ws.home, "t.probe.claude": ws.home, "t.refine": ws.home,
		"gone.bead.g-1": ws.home, "gone.refine": ws.home, "r1": ws.home,
		"t.review.t-2": "/other/home", "t.refine.x": "", "t.probe.agy": "",
	}
	for id, home := range volumes {
		if err := ws.makeVolume(id, home); err != nil {
			t.Fatal(err)
		}
	}
	var log strings.Builder
	d := New(&config.Global{}, []*Repo{{Name: "t"}}, nil, nil, &log)
	d.Workspace = ws
	if err := d.sweepWorkspaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	homes, err := ws.Homes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(maps.Keys(homes))
	want := []string{"gone.bead.g-1", "gone.refine", "r1", "t.bead.t-1", "t.probe.agy", "t.refine.x", "t.review.t-2"}
	if !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
	if !strings.Contains(log.String(), "gone.bead.g-1, gone.refine") {
		t.Errorf("the log does not name the unregistered repo's workspaces:\n%s", log.String())
	}
}

// A probe asks in the first repo whose workspace it gets, and leaves no
// workspace behind in any repo; it fails only when every repo does.
func TestProbeSpecTriesEachRepo(t *testing.T) {
	for _, c := range []struct {
		name   string
		broken []string
		want   string // the repo whose workspace the probe got, "" for none
	}{
		{"the first", nil, "a"},
		{"past a broken one", []string{"a.probe.agy"}, "b"},
		{"none", []string{"a.probe.agy", "b.probe.agy"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := newFakeWorkspace(t.TempDir())
			ws.failPrepare = func(id string) error {
				if slices.Contains(c.broken, id) {
					return fmt.Errorf("image of %s does not build", id)
				}
				return nil
			}
			d := New(&config.Global{}, []*Repo{{Name: "a"}, {Name: "b"}}, nil, nil, nil)
			d.Workspace = ws
			var spec agent.Spec
			remove, err := d.probeSpec(context.Background(), "agy", "agy", &spec)
			if c.want == "" {
				if err == nil {
					t.Fatal("probeSpec succeeded with every repo broken")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if want := ws.repo(c.want + ".probe.agy"); spec.Dir != want {
					t.Errorf("probe in %s, want %s", spec.Dir, want)
				}
				remove()
			}
			if left, _ := ws.List(context.Background(), ""); len(left) != 0 {
				t.Errorf("workspaces left: %v", left)
			}
		})
	}
}
