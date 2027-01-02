package dispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/tart"
)

// TartWorkspace is owned by the dispatcher loop. A running VM is private to
// one job, including repairs. Stopping it leaves the bead's disk resumable.
type TartWorkspace struct {
	settings config.Tart
	docker   *DockerWorkspace
	prefix   string
	network  string
	active   map[string]*tart.Machine
}

func NewTartWorkspace(c config.Tart, docker *DockerWorkspace) *TartWorkspace {
	home := sha256.Sum256([]byte(docker.Home))
	return &TartWorkspace{settings: c, docker: docker, prefix: fmt.Sprintf("factory-ws-%x.", home[:8]), active: make(map[string]*tart.Machine)}
}

// TartImage reads the same trusted revision as the Docker build.
func (r *Repo) TartImage(ctx context.Context, images map[string]string) (string, error) {
	if r.Branch() == "" {
		return "", nil
	}
	head, found, err := r.Git.LookupRef(ctx, "refs/remotes/origin/"+r.Branch())
	if err != nil || !found {
		return "", err
	}
	p, err := r.workspace(ctx, head)
	if err != nil {
		return "", err
	}
	return pipeline.ResolveTart(p.Tart.Image, images)
}

func (d *Dispatcher) resolveWorkspace(ctx context.Context, r *Repo) error {
	image, err := r.TartImage(ctx, d.Global().Tart.Images)
	if err != nil || r.tartImage == image {
		return err
	}
	if len(d.liveIn(r)) > 0 {
		return errors.New("workspace recipe changed, waiting for running jobs to finish")
	}
	if image != "" {
		if d.Tart == nil {
			return errors.New("no Tart workspace available")
		}
		if err := tart.CheckImage(ctx, image); err != nil {
			return err
		}
	}
	r.tartImage = image
	return nil
}

func (w *TartWorkspace) Owner() string { return w.docker.Home }

func (w *TartWorkspace) disks(ctx context.Context) (map[string]tart.Disk, error) {
	disks, err := tart.List(ctx)
	if err != nil {
		return nil, err
	}
	owned := map[string]tart.Disk{}
	for _, disk := range disks {
		if id, ok := strings.CutPrefix(disk.Name, w.prefix); ok && id != "" && config.WorkspaceName(id) == id {
			owned[id] = disk
		}
	}
	return owned, nil
}

func (w *TartWorkspace) Homes(ctx context.Context) (map[string]string, error) {
	disks, err := w.disks(ctx)
	if err != nil {
		return nil, err
	}
	homes := make(map[string]string, len(disks))
	for id := range disks {
		homes[id] = w.Owner()
	}
	return homes, nil
}

func (w *TartWorkspace) List(ctx context.Context, prefix string) ([]string, error) {
	homes, err := w.Homes(ctx)
	if err != nil {
		return nil, err
	}
	return pipeline.OwnWorkspaces(homes, w.Owner(), prefix), nil
}

func (w *TartWorkspace) Exists(ctx context.Context, id string) (bool, error) {
	disks, err := w.disks(ctx)
	_, ok := disks[id]
	return ok, err
}

func (w *TartWorkspace) Sweep(ctx context.Context) error {
	lock, err := w.buildLock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	disks, err := w.disks(ctx)
	if err != nil {
		return err
	}
	for id, disk := range disks {
		if disk.Running {
			if _, err := tart.Command(ctx, "stop", disk.Name); err != nil {
				return err
			}
		}
		if _, err := w.docker.Docker.RemoveLabeled(ctx, tart.NetworkLabel+disk.Name); err != nil {
			return err
		}
		if pipeline.TemplateBuild(id) {
			if _, err := tart.Command(ctx, "delete", disk.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *TartWorkspace) stop(id string) error {
	if m := w.active[id]; m != nil {
		delete(w.active, id)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := m.Output(ctx, "rm", "-f", container.ClaudeTokenFile)
		return errors.Join(err, m.Stop())
	}
	return nil
}

func (w *TartWorkspace) stopAll(logf func(string, ...any)) {
	for id := range w.active {
		if err := w.stop(id); err != nil {
			logf("stopping %s: %v", id, err)
		}
	}
}

func (d *Dispatcher) stopVM(lr *liveRun) {
	if d.Tart == nil || !pipeline.UsesTart(lr.repo.tartImage, lr.start.Skill) {
		return
	}
	id := beadWS(lr.repo, lr.bead.ID)
	if lr.start.Skill == runrec.SkillReview {
		id = reviewWS(lr.repo, lr.bead.ID)
	}
	if err := d.Tart.stop(id); err != nil {
		d.logf("stopping %s: %v", id, err)
	}
}

func (w *TartWorkspace) Remove(ctx context.Context, id string) error {
	if err := w.stop(id); err != nil {
		return err
	}
	disks, err := w.disks(ctx)
	if err != nil {
		return err
	}
	disk, ok := disks[id]
	if !ok {
		return nil
	}
	_, err = tart.Command(ctx, "delete", disk.Name)
	return err
}

func (w *TartWorkspace) Make(context.Context, string) error {
	return errors.New("a Tart workspace needs a repository")
}

func (w *TartWorkspace) machine(ctx context.Context, r *Repo, id string, create bool) (*tart.Machine, error) {
	if m := w.active[id]; m != nil {
		return m, nil
	}
	if id == "" || config.WorkspaceName(id) != id || r.Mirror == "" || r.tartImage == "" {
		return nil, fmt.Errorf("invalid Tart workspace %q, mirror or template", id)
	}
	if len(w.active) >= w.settings.Cap {
		return nil, fmt.Errorf("%w: all Mac slots are busy", pipeline.ErrInfra)
	}
	if err := w.ensureNetwork(ctx); err != nil {
		return nil, err
	}
	disks, err := w.disks(ctx)
	if err != nil {
		return nil, err
	}
	name := w.prefix + id
	disk, exists := disks[id]
	if !exists {
		if !create {
			return nil, fmt.Errorf("no Tart disk for %s", id)
		}
		head, err := r.Git.Head(ctx, "refs/remotes/origin/"+r.Branch())
		if err != nil {
			return nil, err
		}
		image, err := w.imageAt(ctx, r, head, name)
		if err != nil {
			return nil, err
		}
		if image == "" {
			return nil, errors.New("the project no longer requests a Tart image")
		}
	} else if disk.Running {
		return nil, fmt.Errorf("cannot reuse running Tart workspace %s", id)
	}
	if err := tart.Configure(ctx, name, w.settings.CPUs, w.settings.MemoryMB()); err != nil {
		return nil, err
	}
	m, err := tart.Boot(ctx, name, r.Mirror, w.network)
	if err != nil {
		return nil, err
	}
	w.active[id] = m
	if _, err := m.Check(ctx); err != nil {
		if !exists {
			return nil, errors.Join(err, w.Remove(context.WithoutCancel(ctx), id))
		}
		return nil, errors.Join(err, w.stop(id))
	}
	return m, nil
}

func (w *TartWorkspace) step(ctx context.Context, r *Repo, id string, create bool, deadline time.Duration, args []string) ([]byte, error) {
	m, err := w.machine(ctx, r, id, create)
	if err != nil {
		return nil, fmt.Errorf("%w: starting %s: %w", pipeline.ErrInfra, id, err)
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	var b bytes.Buffer
	err = m.Exec(ctx, nil, &b, container.MaxOutput, args...)
	return b.Bytes(), err
}

func (w *TartWorkspace) Clone(ctx context.Context, r *Repo, id, branch, base string) (bool, error) {
	args, err := container.CloneArgs(container.Step{RunID: id, Guest: true}, r.Mirror, branch, base)
	if err != nil {
		return false, err
	}
	out, err := w.step(ctx, r, id, true, cloneDeadline, args)
	if err != nil {
		return false, err
	}
	return container.ParseClone(out)
}

func (w *TartWorkspace) Merge(ctx context.Context, r *Repo, id, base, commit, name, email string) (string, error) {
	args, err := container.MergeArgs(container.Step{RunID: id, Guest: true}, r.Mirror, base, commit, name, email)
	if err != nil {
		return "", err
	}
	out, err := w.step(ctx, r, id, false, mergeDeadline, args)
	if err != nil {
		return "", err
	}
	return container.ParseMerge(out)
}

func (w *TartWorkspace) PinRules(ctx context.Context, r *Repo, id, base string) error {
	args, err := container.PinRulesArgs(container.Step{RunID: id, Guest: true}, base)
	if err != nil {
		return err
	}
	out, err := w.step(ctx, r, id, false, readDeadline, args)
	if err != nil {
		return err
	}
	if string(out) != "pinned\n" {
		return fmt.Errorf("pin-rules step: unexpected output %q", out)
	}
	return nil
}

func (w *TartWorkspace) Clean(ctx context.Context, r *Repo, id string) (bool, error) {
	args, err := container.CleanArgs(container.Step{RunID: id, Guest: true})
	if err != nil {
		return false, err
	}
	out, err := w.step(ctx, r, id, false, readDeadline, args)
	if err != nil {
		return false, err
	}
	return container.ParseClean(out)
}

func (w *TartWorkspace) Bundle(ctx context.Context, r *Repo, id, branch, base, file string) (bool, string, error) {
	args, err := container.BundleArgs(container.Step{RunID: id, Guest: true}, branch, base)
	if err != nil {
		return false, "", err
	}
	m, err := w.machine(ctx, r, id, false)
	if err != nil {
		return false, "", fmt.Errorf("%w: starting %s: %w", pipeline.ErrInfra, id, err)
	}
	ctx, cancel := context.WithTimeout(ctx, bundleDeadline)
	defer cancel()
	err = container.WriteOutput(file, func(out io.Writer) error {
		return m.Exec(ctx, nil, out, container.MaxFile, args...)
	})
	if err != nil {
		return false, "", err
	}
	return readBundle(file)
}

func (w *TartWorkspace) RepoDir(string) string { return container.RepoDir }
func (w *TartWorkspace) InputPath(_, file string) string {
	return container.InputDir + "/" + filepath.Base(file)
}

func (w *TartWorkspace) Prepare(ctx context.Context, r *Repo, id string, providers []string, spec *agent.Spec, inputs []string) error {
	m, err := w.machine(ctx, r, id, false)
	if err != nil {
		return fmt.Errorf("%w: starting %s: %w", pipeline.ErrInfra, id, err)
	}
	if len(providers) != 1 {
		return errors.New("a Tart run needs exactly one provider")
	}
	c := &agent.Container{VM: m, RunID: id, Inputs: inputs}
	w.docker.signIn(c, providers[0])
	spec.Container, spec.Dir = c, container.RepoDir
	return nil
}
