package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	factory "github.com/ericschaal/factory"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/filelock"
)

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
	return w.ImageAt(ctx, r, head)
}

func (w *DockerWorkspace) ImageAt(ctx context.Context, r *Repo, head string) (string, error) {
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
	build.img, build.err = w.preparedDocker(ctx, r, key.head)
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

func (w *DockerWorkspace) build(ctx context.Context, r *Repo, head, image string) (string, error) {
	tmp, err := os.MkdirTemp("", "factory-image-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	recipe := container.Recipe{Image: image}
	hasRecipe, err := r.Git.PathExists(ctx, head, container.RecipePath)
	if err != nil {
		return "", err
	}
	if hasRecipe {
		if image != "" {
			return "", fmt.Errorf("choose either %s [docker].image or %s", config.WorkspacePath, container.RecipePath)
		}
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
	// BaseImage is a tag every repo's recipe shares, on a docker that
	// `factory plan` builds on too, in its own process: the lock holds other
	// builds of it until this recipe's own build is done with it.
	lock, err := filelock.LockContext(ctx, filepath.Join(config.Home(), "base-image.lock"))
	if err != nil {
		return "", fmt.Errorf("waiting for other builds of %s: %w", BaseImage, err)
	}
	defer lock.Close()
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
