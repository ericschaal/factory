package dispatch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/container"
)

// fakeWorkspace keeps each workspace in a folder of its own and plays the
// container steps with plain git there: what the e2e tests run on instead of
// docker. Its git runs as the steps' does, without the clone's hooks or
// fsmonitor, so what a run plants in its clone never runs here either. The
// bundles it writes are real, so the dispatcher's fetch, push and reads of
// the host repo are what they are with docker.
type fakeWorkspace struct {
	root string
	mu   sync.Mutex
	// bundles counts the bundles written, by workspace.
	bundles map[string]int
}

func newFakeWorkspace(root string) *fakeWorkspace {
	return &fakeWorkspace{root: root, bundles: map[string]int{}}
}

func (w *fakeWorkspace) dir(id string) string { return filepath.Join(w.root, id) }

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

func (w *fakeWorkspace) Clone(_ context.Context, r *Repo, id, branch, base string) error {
	dir := w.dir(id)
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	tmp := dir + ".clone"
	_ = os.RemoveAll(tmp)
	if _, err := stepGit(w.root, "clone", "--quiet", "--no-checkout", r.Mirror, tmp); err != nil {
		return err
	}
	start := "origin/" + base
	if _, err := stepGit(tmp, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
		start = "origin/" + branch
	}
	for _, args := range [][]string{
		{"checkout", "--quiet", "--no-track", "-b", branch, start},
		{"config", "user.name", "Run"}, {"config", "user.email", "run@example.com"},
	} {
		if _, err := stepGit(tmp, args...); err != nil {
			return err
		}
	}
	return os.Rename(tmp, dir)
}

func (w *fakeWorkspace) Merge(_ context.Context, r *Repo, id, base, baseCommit, name, email string) (string, error) {
	dir := w.dir(id)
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

func (w *fakeWorkspace) Prepare(_ context.Context, _ *Repo, id, _ string, spec *agent.Spec, _ []string) error {
	spec.Dir = w.dir(id)
	return nil
}

func (w *fakeWorkspace) RepoDir(id string) string { return w.dir(id) }

func (w *fakeWorkspace) InputPath(_, file string) string { return file }

func (w *fakeWorkspace) Clean(_ context.Context, _ *Repo, id string) (bool, error) {
	out, err := stepGit(w.dir(id), "status", "--porcelain")
	if err != nil {
		return false, err
	}
	_, merging := stepGit(w.dir(id), "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return out == "" && merging != nil, nil
}

func (w *fakeWorkspace) Bundle(_ context.Context, _ *Repo, id, branch, baseCommit, file string) (bool, error) {
	dir := w.dir(id)
	n, err := stepGit(dir, "rev-list", "--count", baseCommit+"..refs/heads/"+branch)
	if err != nil {
		return false, err
	}
	if n == "0" {
		return false, nil
	}
	if _, err := stepGit(dir, "bundle", "create", "--quiet", file, baseCommit+"..refs/heads/"+branch); err != nil {
		return false, err
	}
	w.mu.Lock()
	w.bundles[id]++
	w.mu.Unlock()
	return true, nil
}

func (w *fakeWorkspace) Remove(_ context.Context, id string) error { return os.RemoveAll(w.dir(id)) }

func (w *fakeWorkspace) List(_ context.Context, prefix string) ([]string, error) {
	entries, err := os.ReadDir(w.root)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix) && !strings.HasSuffix(e.Name(), ".clone") {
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
