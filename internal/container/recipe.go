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
	b, err = stripJSONC(b)
	if err != nil {
		return Recipe{}, fmt.Errorf("%s: %w", RecipePath, err)
	}
	var dc devcontainer
	if err := json.Unmarshal(b, &dc); err != nil {
		return Recipe{}, fmt.Errorf("%s: %w", RecipePath, err)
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
	real, err := filepath.EvalSymlinks(filepath.Join(dir, p))
	if err != nil {
		return "", err
	}
	if !within(root, real) {
		return "", fmt.Errorf("%s: outside the repo", p)
	}
	return real, nil
}

// within reports whether p is root or below it; both are cleaned absolute
// paths with symlinks resolved.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// stripJSONC turns JSON with comments into JSON: it blanks // and /* */
// comments and drops trailing commas, leaving strings alone.
func stripJSONC(b []byte) ([]byte, error) {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		switch c := b[i]; {
		case c == '"':
			end := stringEnd(b, i)
			out = append(out, b[i:end]...)
			i = end - 1
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			for i < len(b) && b[i] != '\n' {
				i++
			}
			if i < len(b) {
				out = append(out, '\n')
			}
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			end := strings.Index(string(b[i+2:]), "*/")
			if end < 0 {
				return nil, errors.New("unterminated /* comment")
			}
			out = append(out, ' ')
			i += 2 + end + 1
		default:
			out = append(out, c)
		}
	}
	// Comments are gone, so only strings can hide a comma now.
	res := make([]byte, 0, len(out))
	for i := 0; i < len(out); i++ {
		c := out[i]
		if c == '"' {
			end := stringEnd(out, i)
			res = append(res, out[i:end]...)
			i = end - 1
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(out) && strings.IndexByte(" \t\r\n", out[j]) >= 0 {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		res = append(res, c)
	}
	return res, nil
}

// stringEnd returns the index just past the JSON string starting at b[i],
// or len(b) when it is not closed.
func stringEnd(b []byte, i int) int {
	for j := i + 1; j < len(b); j++ {
		switch b[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(b)
}
