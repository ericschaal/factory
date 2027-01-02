package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/plugin"
)

type prepareCmd struct {
	Path string `arg:"" optional:"" type:"existingdir" default:"." help:"Git checkout. Uses committed files at HEAD."`
}

func (prepareCmd) Help() string {
	return `Use mise.toml and mise.lock at the repository root for pinned tools.
For a custom base or a shared setup step, commit .factory/workspace.toml.
Each section is optional.

  [docker]
  image = "debian:bookworm-slim"

  [tart]
  image = "xcode-27.2"

  [prepare]
  script = ".factory/prepare.sh"

The script runs once per image in a temporary snapshot of the commit.
Factory detects dependency manifests and lockfiles, including nested projects.
Use prepare.inputs only for extra files that should invalidate the cache.
Use the existing devcontainer instead of [docker] when the project has one.
The host config maps project names to trusted local VMs. For example,

  [tart.images]
  "xcode-27.2" = "factory-mobile-27.2"

Here the project requests xcode-27.2 and Tart clones factory-mobile-27.2.
Prepare uses the checkout's HEAD. Dispatch uses the remote default branch.`
}

func (c prepareCmd) Run(ctx context.Context) error {
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	root, err := exec.CommandContext(ctx, "git", "-C", c.Path, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return fmt.Errorf("finding Git checkout in %s: %w", c.Path, err)
	}
	r := dispatch.NewRepo(filepath.Clean(strings.TrimSpace(string(root))), &config.Repo{})
	head, err := r.Git.Head(ctx, "HEAD")
	if err != nil {
		return err
	}
	if _, err := container.PinContext(ctx, container.Docker{}); err != nil {
		return err
	}
	fmt.Printf("Preparing %s at %s\n", r.Name, head)
	var checks bytes.Buffer
	if !container.Doctor(ctx, container.Docker{}, runtime.GOOS, &checks) {
		fmt.Fprint(os.Stderr, checks.String())
		return errors.New("unsafe Docker network, see factory doctor")
	}
	dir, err := os.MkdirTemp("", "factory-prepare-plugin-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	r.PluginDir = filepath.Join(dir, "plugin")
	if err := plugin.Write(r.PluginDir, r.Path); err != nil {
		return err
	}
	w := dispatch.NewDockerWorkspace(g.Containers)
	w.Logf = func(format string, a ...any) { fmt.Printf(format+"\n", a...) }
	image, err := w.ImageAt(ctx, r, head)
	if err != nil {
		return err
	}
	fmt.Printf("Docker %s\n", image)
	mac, err := dispatch.NewTartWorkspace(g.Tart, w).ImageAt(ctx, r, head)
	if err != nil {
		return err
	}
	if mac != "" {
		fmt.Printf("Tart %s\n", mac)
	}
	return nil
}
