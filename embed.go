// Package factory embeds the skills, so the factory binary carries the exact
// skill text it was built with.
package factory

import "embed"

// Plugin holds the Claude Code plugin: its manifest, the skills and the shared
// rules the skills read.
//
//go:embed .claude-plugin all:skills shared
var Plugin embed.FS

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
