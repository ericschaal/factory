// Package config reads the factory's config, one file in the factory home
// (config.example.toml), and keeps its control state.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ericschaal/factory/internal/filelock"
)

// Home is the factory's own folder: config, control state, the lock.
// $FACTORY_HOME overrides the default ~/.factory.
func Home() string {
	if h := os.Getenv("FACTORY_HOME"); h != "" {
		return h
	}
	d, err := os.UserHomeDir()
	if err != nil {
		return ".factory-home"
	}
	return filepath.Join(d, ".factory")
}

// Global is ~/.factory/config.toml, the factory's only config. What a repo's
// GitHub settings say (default branch, merge methods, required checks) is
// read from GitHub, not kept here.
type Global struct {
	// Cap on concurrent runs over every repo.
	Cap int `toml:"cap"`
	// Cap on concurrent runs in one repo.
	RepoCap int `toml:"repo_cap"`
	// Merge on a merge verdict. Off: the bead waits at stage:merge as
	// "ready to merge" until the lead merges the PR by hand.
	AutoMerge      bool `toml:"auto_merge"`
	PathScheduling bool `toml:"path_scheduling"`
	// Local time for the daily digest, "HH:MM". Empty turns it off.
	DigestAt string `toml:"digest_at"`
	// Retro turns the daily retro on: friction in the factory's own work,
	// filed as beads in the factory's repo when it is registered.
	Retro    bool `toml:"retro"`
	Telegram struct {
		ChatID int64 `toml:"chat_id"`
	} `toml:"telegram"`
	Containers Containers `toml:"containers"`
	Tart       Tart       `toml:"tart"`
	// Models run every repo's runs: they follow the lead's subscriptions,
	// not the repo.
	Models Models      `toml:"models"`
	Repos  []RepoEntry `toml:"repo"`
}

// Containers is how agent runs get their containers (docs/containers.md).
type Containers struct {
	// Mirrors holds each repo's bare mirror, the one host folder runs see:
	// on a Mac the factory Colima profile shares exactly this folder.
	Mirrors string `toml:"mirrors"`
	// ClaudeAuthVolume is a docker volume holding Claude's long-lived
	// token, which runs mount read-only.
	ClaudeAuthVolume string `toml:"claude_auth_volume"`
	// AgyAuthVolume is a docker volume holding a signed-in ~/.gemini.
	AgyAuthVolume string `toml:"agy_auth_volume"`
	// CodexAuthVolume is a docker volume holding a signed-in Codex's
	// auth.json, which runs refresh in place.
	CodexAuthVolume string `toml:"codex_auth_volume"`
	// Each run's container's share of the docker host.
	CPUs   float64 `toml:"cpus"`
	Memory string  `toml:"memory"`
	PIDs   int     `toml:"pids"`
}

// defaults fills in what c leaves out.
func (c *Containers) defaults() {
	home, _ := os.UserHomeDir()
	if c.Mirrors == "" {
		c.Mirrors = filepath.Join(home, ".factory", "mirrors")
	}
	if c.ClaudeAuthVolume == "" {
		c.ClaudeAuthVolume = "factory-claude-auth"
	}
	if c.AgyAuthVolume == "" {
		c.AgyAuthVolume = "factory-agy-gemini"
	}
	if c.CodexAuthVolume == "" {
		c.CodexAuthVolume = "factory-codex-auth"
	}
	if c.CPUs <= 0 {
		c.CPUs = 4
	}
	if c.Memory == "" {
		c.Memory = "8g"
	}
	if c.PIDs <= 0 {
		c.PIDs = 4096
	}
}

// RepoEntry is one registered repo.
type RepoEntry struct {
	Path string `toml:"path"`
	// Test is the repo's full local check, which implement-bead runs until
	// green, such as "make check".
	Test string `toml:"test"`
}

// Repo is what runs in one repo are configured with.
type Repo struct {
	Models Models
	Test   string
}

// Repo is the config of the registered repo at path.
func (g *Global) Repo(path string) (*Repo, error) {
	e, ok := g.RepoEntry(path)
	if !ok {
		return nil, fmt.Errorf("%s is not registered in %s (run factory init there)", path, GlobalPath())
	}
	if strings.TrimSpace(e.Test) == "" {
		return nil, fmt.Errorf("%s: the [[repo]] entry for %s has no test command", GlobalPath(), path)
	}
	return &Repo{Models: g.Models, Test: e.Test}, nil
}

const globalTemplate = `# factory settings. The dispatcher reads this file again when it changes:
# caps, auto_merge, path_scheduling, models and test commands apply at once; repos,
# runtimes, containers and telegram at its next start.

# Concurrent runs over every repo.
cap = 1
# Concurrent runs in one repo.
repo_cap = 1
# Merge on a merge verdict. Off: the bead waits as "ready to merge" until you
# merge the PR yourself.
auto_merge = false
# Hold new work while its expected write paths overlap in-flight work.
path_scheduling = false
# Local time for the daily digest. Empty turns it off.
digest_at = "18:00"
# The daily retro reads every repo's event log for friction in the factory's
# own work and files it as beads in the factory's repo, for refinement to
# shape. It needs the factory's own checkout registered; other repos' beads
# show only as counts.
retro = false

[models]
# Each model is pinned as <provider>:<exact model id>; the provider picks the
# agent backend: claude (Claude Code), agy (Antigravity, for Gemini models)
# or codex. An "@" after the id sets the reasoning effort, as in
# "codex:gpt-6.2-sol@high". Omit it for the provider's default.
# Each key takes one id or a list of them. Unattended runs skip models at
# their usage limits. implement, implement_advanced, review and replans spread
# runs over the list. Review prefers a model that did not write the code.
# Put your preferred live planner first in plan. Use factory plan --model
# to choose another for one conversation. helper runs its first.
# plan = "claude:claude-opus-5-5"
# implement = "claude:claude-opus-5-5"
# For beads labelled tier:advanced: the planner marks a bead it judges hard,
# and an implementer may hand a bead up once. A model: label overrides both.
# implement_advanced = "claude:claude-fable-5-2"
# review = "claude:claude-opus-5-5@high"
# Cheap helpers, such as CI log summaries.
# helper = "claude:claude-haiku-5-5"
# Backlog refinement, the code audit and the daily retro spread over their
# list like review; each one left out takes plan's list.
# refine = "claude:claude-opus-5-5"
# audit = "claude:claude-opus-5-5"
# retro = "claude:claude-opus-5-5"

[containers]
# Docker is the default runtime (docs/containers.md).
# mirrors = "~/.factory/mirrors"   # absolute path; the only host folder runs see
# claude_auth_volume = "factory-claude-auth"   # docker volume with Claude's token (factory login claude)
# agy_auth_volume = "factory-agy-gemini"   # docker volume with a signed-in ~/.gemini
# codex_auth_volume = "factory-codex-auth"   # docker volume with a signed-in Codex's auth.json
# cpus = 4
# memory = "8g"
# pids = 4096

[tart]
# cap = 1
# cpus = 6
# memory = "16g"

# Map the project's [tart].image name to a local VM shown by tart list.
# Approve only trusted, signed-out templates (docs/containers.md).
# [tart.images]
# "xcode-26.6" = "factory-ios-26.6"
# "xcode-27.2" = "factory-mobile-27.2"

[telegram]
# Your own chat id. The bot token lives in the keychain:
#   security add-generic-password -s factory-telegram -a bot -w <token>
chat_id = 0

# Repos are added by ` + "`factory init`" + `, each with its test command:
# [[repo]]
# path = "/path/to/repo"
# test = "make check"
`

// GlobalPath is the config file.
func GlobalPath() string { return filepath.Join(Home(), "config.toml") }

// LoadGlobal reads the config, writing the template first if there is none.
func LoadGlobal() (*Global, error) {
	p := GlobalPath()
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(Home(), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, []byte(globalTemplate), 0o644); err != nil {
			return nil, err
		}
	}
	return ReadGlobal(p)
}

// ReadGlobal reads the config at p over the defaults and checks it.
func ReadGlobal(p string) (*Global, error) {
	g := &Global{Cap: 1, RepoCap: 1, DigestAt: "18:00", Models: baseModels(), Tart: defaultTart()}
	if err := decodeFile(p, g); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	g.Models.planFollowers()
	if err := g.Models.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if g.Cap < 0 {
		return nil, fmt.Errorf("%s: cap: %d is below 0", p, g.Cap)
	}
	if g.RepoCap < 1 {
		g.RepoCap = 1
	}
	if _, _, err := parseDigestAt(g.DigestAt); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if err := validateRepoPaths(g.Repos); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if err := g.Tart.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	g.Containers.defaults()
	return g, nil
}

// AddRepo registers a repo and its test command in the config, appending to
// the file so comments and hand edits survive. It does nothing if the path is
// registered.
func AddRepo(path, test string) (bool, error) {
	lock, err := filelock.Lock(GlobalPath() + ".lock")
	if err != nil {
		return false, fmt.Errorf("lock repo registration: %w", err)
	}
	defer lock.Close()
	g, err := LoadGlobal()
	if err != nil {
		return false, err
	}
	if registered, err := g.CheckRepoPath(path); registered || err != nil {
		return false, err
	}
	f, err := os.OpenFile(GlobalPath(), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return false, err
	}
	_, err = fmt.Fprintf(f, "\n[[repo]]\npath = %q\ntest = %q\n", path, test)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err == nil, err
}

// decodeFile decodes a TOML file into v and fails on a key v has no field
// for: the decoder would drop it, so a misspelt or renamed key would stop
// applying without a word.
func decodeFile(path string, v any) error {
	md, err := toml.DecodeFile(path, v)
	if err != nil {
		return err
	}
	return knownKeys(md)
}

func knownKeys(md toml.MetaData) error {
	if keys := md.Undecoded(); len(keys) > 0 {
		names := make([]string, len(keys))
		for i, k := range keys {
			names[i] = k.String()
		}
		return fmt.Errorf("unknown key %s", strings.Join(names, ", "))
	}
	return nil
}

// parseDigestAt parses a digest_at value in HH:MM form. An empty or blank
// value turns the digest off (ok is false, err is nil).
func parseDigestAt(raw string) (time.Time, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, nil
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("digest_at: %q must be HH:MM", raw)
	}
	return t, true, nil
}

// DigestTime parses digest_at for the given day in local time.
func (g *Global) DigestTime(day time.Time) (time.Time, bool) {
	t, ok, err := parseDigestAt(g.DigestAt)
	if err != nil || !ok {
		return time.Time{}, false
	}
	return time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, day.Location()), true
}
