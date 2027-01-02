package dispatch

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	factory "github.com/ericschaal/factory"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/tart"
)

// Serialize large builds across processes. A startup sweep holds the same
// lock so it cannot mistake a concurrent factory prepare for a crashed build.
func (w *TartWorkspace) buildLock(ctx context.Context) (*os.File, error) {
	return filelock.LockContext(ctx, filepath.Join(w.Owner(), "tart-build.lock"))
}

func (w *TartWorkspace) ensureNetwork(ctx context.Context) error {
	network, err := tart.NetworkImage(ctx, w.network)
	if err == nil {
		w.network = network
	}
	return err
}

// ImageAt publishes only a successful, stopped, never-signed-in build.
// Its VM never sees the mirror, the plugin or a provider sign-in.
func (w *TartWorkspace) ImageAt(ctx context.Context, r *Repo, head string) (string, error) {
	return w.imageAt(ctx, r, head, "")
}

// Hold the build lock through clone. Another checkout can replace and
// prune this revision as soon as the lock is released.
func (w *TartWorkspace) imageAt(ctx context.Context, r *Repo, head, clone string) (string, error) {
	p, err := r.preparation(ctx, head)
	if err != nil || p.spec.Tart.Image == "" {
		return "", err
	}
	base, err := pipeline.ResolveTart(p.spec.Tart.Image, w.settings.Images)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, buildDeadline)
	defer cancel()
	lock, err := w.buildLock(ctx)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if len(p.ids) > 0 {
		base, err = w.preparedTart(ctx, r, p, base)
		if err != nil {
			return "", err
		}
	} else if clone == "" {
		return base, tart.CheckImage(ctx, base)
	}
	if clone != "" {
		return base, tart.Clone(ctx, base, clone)
	}
	return base, nil
}

func (w *TartWorkspace) preparedTart(ctx context.Context, r *Repo, p preparation, base string) (string, error) {
	id, err := tart.Identity(ctx, base)
	if err != nil {
		return "", err
	}
	prefix := fmt.Sprintf("factory-cache-%x-", sha256.Sum256([]byte(w.prefix+r.Name)))
	image := prefix + p.key("darwin-arm64", id)
	disks, err := tart.List(ctx)
	if err != nil {
		return "", err
	}
	var cached bool
	tmp := w.prefix + "build." + strings.TrimPrefix(image, "factory-cache-")
	for _, d := range disks {
		if d.Name == tmp && !d.Running {
			if _, err := tart.Command(ctx, "delete", tmp); err != nil {
				return "", fmt.Errorf("removing interrupted build: %w", err)
			}
		}
		if d.Name == image {
			if d.Running {
				return "", fmt.Errorf("prepared template %q is running", image)
			}
			cached = true
		}
	}
	if cached {
		w.docker.logf("Reusing Tart tools for %s on %s", r.Name, base)
	} else {
		w.docker.logf("Building Tart tools for %s on %s", r.Name, base)
		if err := w.buildTemplate(ctx, r, p, base, tmp, image); err != nil {
			return "", fmt.Errorf("preparing %s on %s: %w", r.Name, base, err)
		}
	}
	for _, d := range disks {
		if !pipeline.SupersededTemplate(d.Name, prefix, image, d.Running) {
			continue
		}
		if _, err := tart.Command(ctx, "delete", d.Name); err != nil {
			w.docker.logf("removing superseded Tart template %s: %v", d.Name, err)
		}
	}
	return image, nil
}

func (w *TartWorkspace) buildTemplate(ctx context.Context, r *Repo, p preparation, base, tmp, image string) (err error) {
	if err := w.ensureNetwork(ctx); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "factory-tart-prepare-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "project.tar")
	if err := p.archive(ctx, r, file); err != nil {
		return err
	}
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := tart.Clone(ctx, base, tmp); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_, remove := tart.Command(context.Background(), "delete", tmp)
			err = errors.Join(err, remove)
		}
	}()
	if err := tart.Configure(ctx, tmp, w.settings.CPUs, w.settings.MemoryMB()); err != nil {
		return err
	}
	m, err := tart.Boot(ctx, tmp, "", w.network)
	if err != nil {
		return err
	}
	err = m.Exec(ctx, in, io.Discard, container.MaxOutput, "bash", "-c", string(factory.PrepareScript), "bash", p.spec.Prepare.Script)
	if err == nil {
		_, err = m.Check(ctx)
	}
	if err = errors.Join(err, m.Stop()); err != nil {
		return err
	}
	_, err = tart.Command(ctx, "rename", tmp, image)
	return err
}
