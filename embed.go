// Package factory embeds the skills, so the factory binary carries the exact
// skill text it was built with.
package factory

import "embed"

// Plugin holds the Claude Code plugin: its manifest, the skills and the shared
// rules the skills read.
//
//go:embed .claude-plugin all:skills shared
var Plugin embed.FS
