// Package container runs agents in throwaway Docker containers, through the
// docker CLI only: the image a repo asks for, the docker arguments for each
// step of a run, and the checks that the runtime keeps runs off the host and
// the local network.
package container

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tailscale/hujson"
)

// RecipePath is where a repo keeps its image recipe, relative to its root.
var RecipePath = filepath.Join(".devcontainer", "devcontainer.json")

// Recipe is the image a repo's runs use: a prebuilt Image, or one built from
// Dockerfile in Context with Args. The zero Recipe is the factory's default
// image.
type Recipe struct {
	Image      string
	Dockerfile string // absolute
	Context    string // absolute
	Args       map[string]string
}

// Default reports whether r asks for the factory's default image.
func (r Recipe) Default() bool { return r.Image == "" && r.Dockerfile == "" }

// devcontainer holds the only keys of devcontainer.json the factory reads.
// Runtime keys (runArgs, mounts, privileged, capAdd, forwardPorts,
// postCreateCommand…) are left out on purpose: a recipe may add tools to the
// image, never loosen the container the run gets.
type devcontainer struct {
	Image string `json:"image"`
	Build *struct {
		Dockerfile string            `json:"dockerfile"`
		Context    string            `json:"context"`
		Args       map[string]string `json:"args"`
	} `json:"build"`
	// Features are read only to be refused: the factory does not install them.
	Features map[string]any `json:"features"`
}

func parseRecipe(b []byte) (devcontainer, error) {
	var dc devcontainer
	b, err := hujson.Standardize(b)
	if err == nil {
		err = json.Unmarshal(b, &dc)
	}
	if err != nil {
		return dc, fmt.Errorf("%s: %w", RecipePath, err)
	}
	return dc, nil
}

// FullContext reports whether a recipe can read outside .devcontainer.
func FullContext(body string) (bool, error) {
	dc, err := parseRecipe([]byte(body))
	if err != nil || dc.Build == nil {
		return false, err
	}
	return dc.Build.Context != "" && dc.Build.Context != "." || !filepath.IsLocal(dc.Build.Dockerfile), nil
}

// LoadRecipe reads the recipe of the repo at repoDir. A repo without one gets
// the default. Paths in it are relative to its folder and must stay inside the
// repo once symlinks are resolved; build args are taken literally.
func LoadRecipe(repoDir string) (Recipe, error) {
	root, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		return Recipe{}, err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, RecipePath))
	if errors.Is(err, os.ErrNotExist) {
		return Recipe{}, nil
	}
	if err != nil {
		return Recipe{}, err
	}
	if !within(root, path) {
		return Recipe{}, fmt.Errorf("%s: outside the repo", RecipePath)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Recipe{}, err
	}
	dc, err := parseRecipe(b)
	if err != nil {
		return Recipe{}, err
	}
	if len(dc.Features) > 0 {
		return Recipe{}, fmt.Errorf("%s: features are not supported: install the tools in the recipe's Dockerfile", RecipePath)
	}
	switch {
	case dc.Image != "" && dc.Build != nil:
		return Recipe{}, fmt.Errorf("%s: has both image and build", RecipePath)
	case dc.Image != "":
		if strings.HasPrefix(dc.Image, "-") || strings.ContainsAny(dc.Image, " \t\n") {
			return Recipe{}, fmt.Errorf("%s: image %q is not an image name", RecipePath, dc.Image)
		}
		return Recipe{Image: dc.Image}, nil
	case dc.Build == nil || dc.Build.Dockerfile == "":
		return Recipe{}, fmt.Errorf("%s: names no image and no build.dockerfile", RecipePath)
	}
	dir := filepath.Dir(path)
	dockerfile, err := inRepo(root, dir, dc.Build.Dockerfile)
	if err != nil {
		return Recipe{}, fmt.Errorf("%s: build.dockerfile: %w", RecipePath, err)
	}
	if fi, err := os.Stat(dockerfile); err != nil || !fi.Mode().IsRegular() {
		return Recipe{}, fmt.Errorf("%s: build.dockerfile %s is not a file", RecipePath, dc.Build.Dockerfile)
	}
	context := dc.Build.Context
	if context == "" {
		context = "."
	}
	ctxDir, err := inRepo(root, dir, context)
	if err != nil {
		return Recipe{}, fmt.Errorf("%s: build.context: %w", RecipePath, err)
	}
	if fi, err := os.Stat(ctxDir); err != nil || !fi.IsDir() {
		return Recipe{}, fmt.Errorf("%s: build.context %s is not a folder", RecipePath, context)
	}
	return Recipe{Dockerfile: dockerfile, Context: ctxDir, Args: dc.Build.Args}, nil
}

// inRepo resolves the relative path p from dir, following symlinks, and
// refuses it unless it stays inside root.
func inRepo(root, dir, p string) (string, error) {
	if filepath.IsAbs(p) {
		return "", fmt.Errorf("%s: not a relative path", p)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(dir, p))
	if err != nil {
		return "", err
	}
	if !within(root, resolved) {
		return "", fmt.Errorf("%s: outside the repo", p)
	}
	return resolved, nil
}

// within reports whether p is root or below it; both are cleaned absolute
// paths with symlinks resolved.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
