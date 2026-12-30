package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/sh"
)

// DockerWorkspace keeps each workspace in a docker volume (container.Volume)
// and runs each of its steps in a container with no network
// (docs/containers.md). Its image is built per repo, from the repo's recipe
// at the head of its default branch as the host repo has it.
type DockerWorkspace struct {
	Docker     container.Docker
	Limits     container.Limits
	ClaudeAuth string // docker volume with Claude's token
	AgyAuth    string // docker volume with agy's signed-in ~/.gemini
	CodexAuth  string // docker volume with Codex's signed-in auth.json
	// Home is the factory home that labels the volumes and containers this
	// dispatcher makes: List and Sweep see only those.
	Home string
	// Logf logs what Sweep does not fail on; nil logs to stderr.
	Logf func(format string, a ...any)

	mu     sync.Mutex
	images map[imageKey]*imageBuild
	// baseMu holds builds of BaseImage, a tag every repo's recipe shares,
	// until the recipe's own build is done with it.
	baseMu sync.Mutex
}

// NewDockerWorkspace is a DockerWorkspace with the settings c.
func NewDockerWorkspace(c config.Containers) *DockerWorkspace {
	return &DockerWorkspace{Limits: container.Limits{CPUs: c.CPUs, Memory: c.Memory, PIDs: c.PIDs},
		ClaudeAuth: c.ClaudeAuthVolume, AgyAuth: c.AgyAuthVolume, CodexAuth: c.CodexAuthVolume, Home: config.Home()}
}

// Step deadlines. Clone and bundle grow with the repo; the rest are small.
const (
	cloneDeadline  = 15 * time.Minute
	mergeDeadline  = 5 * time.Minute
	readDeadline   = 2 * time.Minute
	bundleDeadline = 10 * time.Minute
	// buildDeadline bounds a repo's image build; a cold build of the
	// default image takes minutes.
	buildDeadline = 30 * time.Minute
	// pruneDeadline bounds Sweep's prunes of build cache and images.
	pruneDeadline = 10 * time.Minute
	// buildCacheKeep is how long build cache no build used is kept: a week
	// covers a recipe that changes rarely.
	buildCacheKeep = 7 * 24 * time.Hour
)

// infra marks err, from a docker command that runs nothing of a run's or a
// repo's, as the runtime's fault when pipeline.InfraFailure says so.
func infra(what string, err error) error {
	if err == nil {
		return nil
	}
	var se *sh.Error
	if errors.As(err, &se) && pipeline.InfraFailure(se.Code, se.Stderr) {
		return fmt.Errorf("%s: %w: %w", what, pipeline.ErrInfra, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// stepInfra marks err, from a docker command that ran a step or a build, as
// the runtime's fault when pipeline.StepInfraFailure says so: its stderr is
// the step's too, so the daemon is asked whether it answers.
func (w *DockerWorkspace) stepInfra(ctx context.Context, what string, err error) error {
	if err == nil {
		return nil
	}
	var se *sh.Error
	if errors.As(err, &se) {
		answers := true
		if se.Code != 125 {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			_, derr := w.Docker.Output(ctx, "version", "--format", "{{.Server.Version}}")
			cancel()
			answers = derr == nil
		}
		if pipeline.StepInfraFailure(se.Code, answers) {
			return fmt.Errorf("%s: %w: %w", what, pipeline.ErrInfra, err)
		}
	}
	return fmt.Errorf("%s: %w", what, err)
}

func (w *DockerWorkspace) step(ctx context.Context, r *Repo, id string, deadline time.Duration) (container.Step, error) {
	img, err := w.image(ctx, r)
	return container.Step{RunID: id, Home: w.Home, Image: img, Limits: w.Limits, Deadline: deadline}, err
}

func (w *DockerWorkspace) Exists(ctx context.Context, id string) (bool, error) {
	ok, err := w.Docker.VolumeExists(ctx, container.Volume(id))
	return ok, infra("volume "+container.Volume(id), err)
}

func (w *DockerWorkspace) Make(ctx context.Context, id string) error {
	return infra("creating volume "+container.Volume(id), w.Docker.VolumeCreate(ctx, container.Volume(id), w.Home))
}

func (w *DockerWorkspace) Clone(ctx context.Context, r *Repo, id, branch, base string) (bool, error) {
	s, err := w.step(ctx, r, id, cloneDeadline)
	if err != nil {
		return false, err
	}
	args, err := container.CloneArgs(s, r.Mirror, branch, base)
	if err != nil {
		return false, err
	}
	if err := w.Docker.VolumeCreate(ctx, container.Volume(id), w.Home); err != nil {
		return false, infra("creating volume "+container.Volume(id), err)
	}
	out, err := w.Docker.Output(ctx, args...)
	if err != nil {
		return false, w.stepInfra(ctx, "clone step", err)
	}
	return container.ParseClone(out)
}

func (w *DockerWorkspace) Merge(ctx context.Context, r *Repo, id, base, baseCommit, name, email string) (string, error) {
	s, err := w.step(ctx, r, id, mergeDeadline)
	if err != nil {
		return "", err
	}
	args, err := container.MergeArgs(s, r.Mirror, base, baseCommit, name, email)
	if err != nil {
		return "", err
	}
	out, err := w.Docker.Output(ctx, args...)
	if err != nil {
		return "", w.stepInfra(ctx, "merge step", err)
	}
	return container.ParseMerge(out)
}

func (w *DockerWorkspace) PinRules(ctx context.Context, r *Repo, id, base string) error {
	s, err := w.step(ctx, r, id, readDeadline)
	if err != nil {
		return err
	}
	args, err := container.PinRulesArgs(s, base)
	if err != nil {
		return err
	}
	out, err := w.Docker.Output(ctx, args...)
	if err != nil {
		return w.stepInfra(ctx, "pin-rules step", err)
	}
	if string(out) != "pinned\n" {
		return fmt.Errorf("pin-rules step: unexpected output %q", out)
	}
	return nil
}

func (w *DockerWorkspace) Prepare(ctx context.Context, r *Repo, id string, providers []string, spec *agent.Spec, inputs []string) error {
	img, err := w.image(ctx, r)
	if err != nil {
		return err
	}
	c := &agent.Container{Image: img, RunID: id, Home: w.Home, Mirror: r.Mirror, Limits: w.Limits, Inputs: inputs}
	for _, p := range providers {
		w.signIn(c, p)
	}
	spec.Container, spec.Dir = c, container.RepoDir
	return nil
}

// signIn gives c provider's sign-in.
func (w *DockerWorkspace) signIn(c *agent.Container, provider string) {
	switch provider {
	case "claude":
		c.ClaudeAuth = w.ClaudeAuth
	case "agy":
		c.AgyAuth = w.AgyAuth
	case "codex":
		c.CodexAuth = w.CodexAuth
	}
}

func (w *DockerWorkspace) RepoDir(string) string { return container.RepoDir }

func (w *DockerWorkspace) InputPath(_, file string) string {
	return container.InputDir + "/" + filepath.Base(file)
}

func (w *DockerWorkspace) Clean(ctx context.Context, r *Repo, id string) (bool, error) {
	s, err := w.step(ctx, r, id, readDeadline)
	if err != nil {
		return false, err
	}
	args, err := container.CleanArgs(s)
	if err != nil {
		return false, err
	}
	out, err := w.Docker.Output(ctx, args...)
	if err != nil {
		return false, w.stepInfra(ctx, "clean step", err)
	}
	return container.ParseClean(out)
}

func (w *DockerWorkspace) Bundle(ctx context.Context, r *Repo, id, branch, baseCommit, file string) (bool, string, error) {
	s, err := w.step(ctx, r, id, bundleDeadline)
	if err != nil {
		return false, "", err
	}
	args, err := container.BundleArgs(s, branch, baseCommit)
	if err != nil {
		return false, "", err
	}
	if err := w.Docker.OutputFile(ctx, file, args...); err != nil {
		return false, "", w.stepInfra(ctx, "bundle step", err)
	}
	f, err := os.Open(file)
	if err != nil {
		return false, "", err
	}
	defer f.Close()
	start := make([]byte, 128)
	n, _ := io.ReadFull(f, start)
	if at, ok := container.NoCommits(start[:n]); ok {
		return false, at, nil
	}
	return true, "", nil
}

// Remove removes the workspace's containers, which a killed step or run may
// have left holding its volume, then the volume.
func (w *DockerWorkspace) Remove(ctx context.Context, id string) error {
	if _, err := w.Docker.RemoveLabeled(ctx, container.RunLabel+"="+id); err != nil {
		return infra("removing the containers of "+id, err)
	}
	return infra("removing volume "+container.Volume(id), w.Docker.VolumeRemove(ctx, container.Volume(id)))
}

func (w *DockerWorkspace) List(ctx context.Context, prefix string) ([]string, error) {
	homes, err := w.Homes(ctx)
	if err != nil {
		return nil, err
	}
	return pipeline.OwnWorkspaces(homes, w.Home, prefix), nil
}

func (w *DockerWorkspace) Owner() string { return w.Home }

func (w *DockerWorkspace) Homes(ctx context.Context) (map[string]string, error) {
	vs, err := w.Docker.Volumes(ctx, container.Volume(""))
	if err != nil {
		return nil, infra("listing volumes", err)
	}
	homes := map[string]string{}
	for v, home := range vs {
		homes[strings.TrimPrefix(v, container.Volume(""))] = home
	}
	return homes, nil
}

// Sweep removes every container this home's runs and steps left, makes
// sure the runs' network is there, and frees what a rebuild brings back: old
// build cache and dangling images. A failed prune is logged, not returned.
func (w *DockerWorkspace) Sweep(ctx context.Context) error {
	if w.Home == "" {
		return errors.New("the workspaces have no factory home to tell theirs by")
	}
	if _, err := w.Docker.RemoveLabeled(ctx, container.HomeLabel+"="+w.Home); err != nil {
		return infra("removing leftover agent containers", err)
	}
	if err := w.Docker.NetworkEnsure(ctx, container.Network); err != nil {
		return infra("network "+container.Network, err)
	}
	pctx, cancel := context.WithTimeout(ctx, pruneDeadline)
	defer cancel()
	if err := w.Docker.PruneBuildCache(pctx, buildCacheKeep); err != nil {
		w.logf("pruning the docker build cache: %v", err)
	}
	if err := w.Docker.PruneDanglingImages(pctx); err != nil {
		w.logf("pruning dangling docker images: %v", err)
	}
	return nil
}

func (w *DockerWorkspace) logf(format string, a ...any) {
	if w.Logf == nil {
		fmt.Fprintf(os.Stderr, format+"\n", a...)
		return
	}
	w.Logf(format, a...)
}
