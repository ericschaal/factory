package dispatch

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	factory "github.com/ericschaal/factory"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/pipeline"
)

// The cache key is independent of the source snapshot needed on a miss.
type preparation struct {
	spec config.Workspace
	head string
	ids  map[string]string
}

func (r *Repo) workspace(ctx context.Context, head string) (config.Workspace, error) {
	body, found, err := r.Git.Show(ctx, head, config.WorkspacePath)
	if err != nil || !found {
		return config.Workspace{}, err
	}
	return config.ParseWorkspace(body)
}

func (r *Repo) preparation(ctx context.Context, head string) (preparation, error) {
	spec, err := r.workspace(ctx, head)
	if err != nil {
		return preparation{}, err
	}
	p := preparation{spec: spec, head: head}
	locked, err := r.Git.PathExists(ctx, head, "mise.lock")
	if err != nil || (!locked && spec.Prepare.Script == "") {
		return p, err
	}
	setup := spec.Prepare
	p.ids, err = r.Git.FileIDs(ctx, head, func(name string) bool {
		if name == "mise.toml" || name == ".mise.toml" || name == "mise.lock" {
			return true
		}
		return setup.Script != "" && (name == setup.Script || pipeline.DependencyFile(name) || slices.Contains(setup.Inputs, name))
	})
	if err != nil {
		return p, err
	}
	if locked && p.ids["mise.toml"] == "" && p.ids[".mise.toml"] == "" {
		return p, fmt.Errorf("mise.lock requires mise.toml or .mise.toml at %s", head)
	}
	for _, name := range append([]string{setup.Script}, setup.Inputs...) {
		if name != "" && p.ids[name] == "" {
			return p, fmt.Errorf("image setup requires %s at %s", name, head)
		}
	}
	return p, nil
}

func (p preparation) key(parts ...string) string {
	h := sha256.New()
	for _, s := range parts {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}
	fmt.Fprintf(h, "%d:%s%d:%s", len(factory.PrepareScript), factory.PrepareScript, len(p.spec.Prepare.Script), p.spec.Prepare.Script)
	for _, name := range slices.Sorted(maps.Keys(p.ids)) {
		b := p.ids[name]
		fmt.Fprintf(h, "%d:%s%d:%s", len(name), name, len(b), b)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (p preparation) archive(ctx context.Context, r *Repo, file string) error {
	// Only a project setup script needs the sources. A mise-only install
	// can avoid copying the rest of a large monorepo.
	var paths []string
	if p.spec.Prepare.Script == "" {
		paths = slices.Sorted(maps.Keys(p.ids))
	}
	return r.Git.ArchiveFile(ctx, p.head, file, paths...)
}

// Include the plugin, which can contain project-specific overrides, and
// every file the recipe Dockerfile can copy from its build context.
func (w *DockerWorkspace) dockerKey(ctx context.Context, r *Repo, head string, p preparation) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(os.DirFS(r.PluginDir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink in plugin: %s", path)
		}
		b, err := os.ReadFile(filepath.Join(r.PluginDir, path))
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%d:%s%d:%s", len(path), path, len(b), b)
		return nil
	})
	if err != nil {
		return "", err
	}
	recipe := p.spec.Docker.Image
	body, found, err := r.Git.Show(ctx, head, container.RecipePath)
	if err != nil {
		return "", err
	}
	if found {
		if recipe != "" {
			return "", fmt.Errorf("choose either %s [docker].image or %s", config.WorkspacePath, container.RecipePath)
		}
		full, err := container.FullContext(body)
		if err != nil {
			return "", err
		}
		ref := head + ":.devcontainer"
		if full {
			ref = head + "^{tree}"
		}
		recipe, err = r.Git.Head(ctx, ref)
		if err != nil {
			return "", err
		}
	}
	platform, err := w.Docker.Output(ctx, "version", "--format", "{{.Server.Os}}/{{.Server.Arch}}")
	if err != nil {
		return "", err
	}
	return p.key(string(platform), recipe, string(h.Sum(nil)), string(factory.Dockerfile), string(factory.LayerDockerfile), string(factory.PrepareDockerfile)), nil
}

// Keep one prepared tag. Docker replaces it only after the new layer builds.
func (w *DockerWorkspace) preparedDocker(ctx context.Context, r *Repo, head string) (string, error) {
	p, err := r.preparation(ctx, head)
	if err != nil {
		return "", err
	}
	// A revision without a lockfile can also replace the tag used by FROM.
	tag := "factory-ready-" + imageName(r)
	lock, err := filelock.LockContext(ctx, filepath.Join(config.Home(), tag+".lock"))
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if len(p.ids) == 0 {
		return w.build(ctx, r, head, p.spec.Docker.Image)
	}
	key, err := w.dockerKey(ctx, r, head, p)
	if err != nil {
		return "", err
	}
	out, err := w.Docker.Output(ctx, "image", "inspect", "--format", `{{.Id}} {{index .Config.Labels "factory.prepare"}}`, tag)
	if err == nil {
		id, k, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if k == key && strings.HasPrefix(id, "sha256:") {
			w.logf("Reusing Docker tools for %s", r.Name)
			return id, nil
		}
	} else if !strings.Contains(strings.ToLower(err.Error()), "no such image") && !strings.Contains(strings.ToLower(err.Error()), "no such object") {
		return "", err
	}
	w.logf("Building Docker tools for %s", r.Name)
	if _, err := w.build(ctx, r, head, p.spec.Docker.Image); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "factory-prepare-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), factory.PrepareDockerfile, 0600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "prepare.sh"), factory.PrepareScript, 0644); err != nil {
		return "", err
	}
	if err := p.archive(ctx, r, filepath.Join(dir, "project.tar")); err != nil {
		return "", err
	}
	args := map[string]string{"BASE": repoImage(r), "KEY": key, "SCRIPT": p.spec.Prepare.Script}
	img, err := w.Docker.Build(ctx, tag, filepath.Join(dir, "Dockerfile"), dir, args, "")
	if err != nil {
		return "", fmt.Errorf("preparing Docker tools: %w", err)
	}
	return img, nil
}
