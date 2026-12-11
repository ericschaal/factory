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

	factory "github.com/ericschaal/factory"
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

type imageKey struct {
	checkout string
	head     string
}

// imageBuild is a build of a repo's image, done when done is closed.
type imageBuild struct {
	done chan struct{}
	img  string
	err  error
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

func (w *DockerWorkspace) Prepare(ctx context.Context, r *Repo, id, provider string, spec *agent.Spec, inputs []string) error {
	img, err := w.image(ctx, r)
	if err != nil {
		return err
	}
	c := &agent.Container{Image: img, RunID: id, Home: w.Home, Mirror: r.Mirror, Limits: w.Limits, Inputs: inputs}
	w.signIn(c, provider)
	spec.Container, spec.Dir = c, container.RepoDir
	return nil
}

// signIn gives c provider's sign-in, and no other's.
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

// Image tags. BaseImage carries the agent CLIs and the repo's factory
// plugin; a recipe's image gets them copied in from it
// (factory.LayerDockerfile), whether the recipe names an image or a
// Dockerfile, which is built first as recipeImage.
const BaseImage = "factory-base"

func repoImage(r *Repo) string { return "factory-repo-" + imageName(r) }

func recipeImage(r *Repo) string { return "factory-recipe-" + imageName(r) }

func imageName(r *Repo) string {
	return strings.ToLower(config.WorkspaceName(r.Name))
}

// Image is the image r's runs use, built if it is not yet (image).
func (w *DockerWorkspace) Image(ctx context.Context, r *Repo) (string, error) { return w.image(ctx, r) }

// image is the image r's runs use, built (docker's layer cache makes a
// rebuild cheap) when the head of r's default branch changes: from the repo's recipe
// there, or the factory's default image. The recipe and its build context
// are read from the host repo at that head, never from a run. Callers for
// the same repo and head wait for one build; a failed build is tried again
// by the next caller.
func (w *DockerWorkspace) image(ctx context.Context, r *Repo) (string, error) {
	head, err := r.Git.Head(ctx, "refs/remotes/origin/"+r.Branch())
	if err != nil {
		return "", err
	}
	key := imageKey{checkout: r.Git.Dir, head: head}
	for {
		w.mu.Lock()
		build := w.images[key]
		if build == nil {
			if w.images == nil {
				w.images = map[imageKey]*imageBuild{}
			}
			build = &imageBuild{done: make(chan struct{})}
			w.images[key] = build
			w.mu.Unlock()
			return w.buildImage(ctx, r, key, build)
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-build.done:
		}
		if build.err != nil || w.Docker.ImageExists(ctx, build.img) {
			return build.img, build.err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		w.mu.Lock()
		if w.images[key] == build {
			delete(w.images, key)
		}
		w.mu.Unlock()
	}
}

func (w *DockerWorkspace) buildImage(ctx context.Context, r *Repo, key imageKey, build *imageBuild) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, buildDeadline)
	defer cancel()
	build.img, build.err = w.build(ctx, r, key.head)
	w.mu.Lock()
	defer w.mu.Unlock()
	defer close(build.done)
	if build.err != nil {
		delete(w.images, key)
		return "", build.err
	}
	for k, other := range w.images {
		if k.checkout == key.checkout && k != key {
			select {
			case <-other.done:
				delete(w.images, k)
			default:
				// Another revision is still being built.
			}
		}
	}
	return build.img, nil
}

func (w *DockerWorkspace) build(ctx context.Context, r *Repo, head string) (string, error) {
	tmp, err := os.MkdirTemp("", "factory-image-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	recipe := container.Recipe{}
	hasRecipe, err := r.Git.PathExists(ctx, head, container.RecipePath)
	if err != nil {
		return "", err
	}
	if hasRecipe {
		src := filepath.Join(tmp, "repo")
		if err := os.Mkdir(src, 0o755); err != nil {
			return "", err
		}
		if err := r.Git.Archive(ctx, head, src); err != nil {
			return "", err
		}
		if recipe, err = container.LoadRecipe(src); err != nil {
			return "", err
		}
	}
	factoryCtx := filepath.Join(tmp, "factory")
	if err := os.MkdirAll(factoryCtx, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(factoryCtx, "Dockerfile"), factory.Dockerfile, 0o644); err != nil {
		return "", err
	}
	if r.PluginDir == "" {
		return "", errors.New("the repo has no factory plugin to put in its image")
	}
	if err := os.CopyFS(filepath.Join(factoryCtx, "plugin"), os.DirFS(r.PluginDir)); err != nil {
		return "", err
	}
	dockerfile := filepath.Join(factoryCtx, "Dockerfile")
	if recipe.Default() {
		img, err := w.Docker.Build(ctx, repoImage(r), dockerfile, factoryCtx, nil, "default")
		return img, w.stepInfra(ctx, "building the default image", err)
	}
	w.baseMu.Lock()
	defer w.baseMu.Unlock()
	if _, err := w.Docker.Build(ctx, BaseImage, dockerfile, factoryCtx, nil, "base"); err != nil {
		return "", w.stepInfra(ctx, "building "+BaseImage, err)
	}
	from := recipe.Image
	if recipe.Dockerfile != "" {
		from = recipeImage(r)
		if _, err := w.Docker.Build(ctx, from, recipe.Dockerfile, recipe.Context, recipe.Args, ""); err != nil {
			return "", w.stepInfra(ctx, "building the repo's recipe Dockerfile", err)
		}
	}
	layer := filepath.Join(factoryCtx, "layer.Dockerfile")
	if err := os.WriteFile(layer, factory.LayerDockerfile, 0o644); err != nil {
		return "", err
	}
	args := map[string]string{"RECIPE_IMAGE": from, "BASE": BaseImage}
	img, err := w.Docker.Build(ctx, repoImage(r), layer, factoryCtx, args, "")
	return img, w.stepInfra(ctx, layerFailure(from), err)
}

// layerFailure says what adding the agents to the recipe's image from needs,
// for when that fails: the error keeps only the start of docker's output,
// and the layer's own message is near its end.
func layerFailure(from string) string {
	return "adding the agents to the recipe's image " + from +
		": its final image must be Debian or Ubuntu, with glibc and apt-get (for an Alpine one, use the Debian variant" +
		" of the same image, such as node:26-bookworm-slim for node:26-alpine), and user agent (uid 1000, HOME=/home/agent)" +
		" must be able to run git and the agent CLIs: install tools system-wide or as uid 1000, not for root alone"
}
