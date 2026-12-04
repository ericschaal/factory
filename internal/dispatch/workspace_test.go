package dispatch

import (
	"context"
	"fmt"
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
	mu   sync.Mutex
	// bundles counts the bundles written, by workspace.
	bundles map[string]int
	// failClone, when set, fails the clone step of workspace id with the
	// error it returns, after the volume is made, as a killed step does.
	failClone func(id string) error
	// failPrepare, when set, fails Prepare of workspace id with the error it
	// returns, as a repo whose image fails to build does.
	failPrepare func(id string) error
}

func newFakeWorkspace(root string) *fakeWorkspace {
	return &fakeWorkspace{root: root, bundles: map[string]int{}}
}

// dir is workspace id's volume.
func (w *fakeWorkspace) dir(id string) string { return filepath.Join(w.root, id) }

func (w *fakeWorkspace) repo(id string) string { return filepath.Join(w.dir(id), "repo") }

// volumeMark marks a folder as a fake workspace's volume.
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
	if err := os.MkdirAll(w.dir(id), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(w.dir(id), volumeMark), nil, 0o644)
}

func (w *fakeWorkspace) Clone(_ context.Context, r *Repo, id, branch, base string) (bool, error) {
	if err := os.MkdirAll(w.dir(id), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(w.dir(id), volumeMark), nil, 0o644); err != nil {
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
	if _, err := stepGit(tmp, "checkout", "--quiet", "--no-track", "-b", branch, start); err != nil {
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

// Prepare delivers the inputs into the volume, as the input step does.
func (w *fakeWorkspace) Prepare(_ context.Context, _ *Repo, id, _ string, spec *agent.Spec, inputs []string) error {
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

func (w *fakeWorkspace) Remove(_ context.Context, id string) error { return os.RemoveAll(w.dir(id)) }

func (w *fakeWorkspace) List(_ context.Context, prefix string) ([]string, error) {
	entries, err := os.ReadDir(w.root)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

func (w *fakeWorkspace) Sweep(context.Context) error { return os.MkdirAll(w.root, 0o755) }

func (w *fakeWorkspace) exists(id string) bool {
	_, err := os.Stat(w.dir(id))
	return err == nil
}

// The sweep at the start removes every repo's review and refinement
// workspaces, and every workspace of a repo no longer registered; it keeps a
// registered repo's bead workspaces and anything not shaped like a workspace.
func TestSweepWorkspaces(t *testing.T) {
	ws := newFakeWorkspace(t.TempDir())
	for _, id := range []string{"t.bead.t-1", "t.review.t-1", "t.probe.claude", "t.refine", "gone.bead.g-1", "gone.refine", "r1"} {
		if err := os.MkdirAll(ws.dir(id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d := New(&config.Global{}, []*Repo{{Name: "t"}}, nil, nil, nil)
	d.Workspace = ws
	if err := d.sweepWorkspaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := ws.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"r1", "t.bead.t-1"}; !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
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
