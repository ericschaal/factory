package config

import (
	"fmt"
	"io/fs"
	"strings"

	"github.com/BurntSushi/toml"
)

const WorkspacePath = ".factory/workspace.toml"

type Workspace struct {
	Docker struct {
		Image string `toml:"image"`
	} `toml:"docker"`
	Tart struct {
		Image string `toml:"image"`
	} `toml:"tart"`
	Prepare struct {
		Script string   `toml:"script"`
		Inputs []string `toml:"inputs"`
	} `toml:"prepare"`
}

// ParseWorkspace reads data only. Project commands run inside a build
// before the agent signs in.
func ParseWorkspace(body string) (Workspace, error) {
	var w Workspace
	md, err := toml.Decode(body, &w)
	if err == nil {
		err = knownKeys(md)
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("%s: %w", WorkspacePath, err)
	}
	for key, image := range map[string]string{"docker": w.Docker.Image, "tart": w.Tart.Image} {
		if md.IsDefined(key) && (image == "" || strings.HasPrefix(image, "-") || strings.ContainsAny(image, " \t\n\r\x00")) {
			return Workspace{}, fmt.Errorf("%s: invalid %s.image %q", WorkspacePath, key, image)
		}
	}
	if md.IsDefined("prepare") {
		for _, name := range append([]string{w.Prepare.Script}, w.Prepare.Inputs...) {
			if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\\n\r\x00") || strings.HasPrefix(name, "-") {
				return Workspace{}, fmt.Errorf("%s: invalid preparation file %q", WorkspacePath, name)
			}
		}
	}
	return w, nil
}
