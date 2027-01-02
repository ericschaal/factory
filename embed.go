// Package factory embeds the skills, so the factory binary carries the exact
// skill text it was built with.
package factory

import (
	"embed"
	"io/fs"
)

//go:embed all:plugin
var plugin embed.FS

// Plugin holds the plugin in plugin/, rooted there: its manifests, the
// skills and the shared rules the skills read. It lives in its own folder so
// that installers which write skills to a repo's top-level skills/ never mix
// theirs into it.
var Plugin = must(fs.Sub(plugin, "plugin"))

func must(f fs.FS, err error) fs.FS {
	if err != nil {
		panic(err)
	}
	return f
}

// Colima is the Colima profile agent runs use on a Mac, less its provision
// step (container.ColimaProfile adds it).
//
//go:embed container/colima-factory.yaml
var Colima []byte

// Firewall is the script that keeps containers off the docker host and its
// LAN: the Colima profile runs it at boot, a Linux host runs it as is.
//
//go:embed container/firewall.sh
var Firewall []byte

// Dockerfile builds the factory's images for agent runs, with the plugin at
// plugin/ in its build context.
//
//go:embed container/Dockerfile
var Dockerfile []byte

// LayerDockerfile adds the agents of the factory's base image to a repo's
// own image (container/layer.Dockerfile): build args RECIPE_IMAGE and BASE.
//
//go:embed container/layer.Dockerfile
var LayerDockerfile []byte

//go:embed container/prepare.sh
var PrepareScript []byte

//go:embed container/prepare.Dockerfile
var PrepareDockerfile []byte
