// Package web holds the lead's board page (internal/board serves it), built
// from this directory's Svelte source with `npm run build`. The build is
// committed, so `go install` needs no Node; CI checks it matches the source.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Page is the built page: index.html and its assets.
var Page, _ = fs.Sub(dist, "dist")
