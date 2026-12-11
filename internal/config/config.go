// Package config reads the factory's config, one file in the factory home
// (config.example.toml), and keeps its control state.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ericschaal/factory/internal/agentrun"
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
	for _, e := range g.Repos {
		if filepath.Clean(e.Path) != filepath.Clean(path) {
			continue
		}
		if strings.TrimSpace(e.Test) == "" {
			return nil, fmt.Errorf("%s: the [[repo]] entry for %s has no test command", GlobalPath(), path)
		}
		return &Repo{Models: g.Models, Test: e.Test}, nil
	}
	return nil, fmt.Errorf("%s is not registered in %s (run factory init there)", path, GlobalPath())
}

const globalTemplate = `# factory settings. The dispatcher reads this file again when it changes:
# caps, auto_merge, path_scheduling, models and test commands apply at once; repos,
# containers and telegram at its next start.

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
# or codex. An "@" after the id sets the reasoning effort for claude and
# codex, as in "codex:gpt-6.2-sol@high"; without it the provider's default
# applies. Each key takes one id or a list of them. Every role skips a model
# at its usage limit. implement, implement_advanced and review spread their
# runs over the list; the review prefers a model that did not write the code.
# plan runs replans the same way, and factory plan on its first model with an
# interactive session. helper runs its first. These are the defaults.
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
# Agent runs run in containers (docs/containers.md). These are the defaults.
# mirrors = "~/.factory/mirrors"   # absolute path; the only host folder runs see
# claude_auth_volume = "factory-claude-auth"   # docker volume with Claude's token (factory login claude)
# agy_auth_volume = "factory-agy-gemini"   # docker volume with a signed-in ~/.gemini
# codex_auth_volume = "factory-codex-auth"   # docker volume with a signed-in Codex's auth.json
# cpus = 4
# memory = "8g"
# pids = 4096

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
	g := &Global{Cap: 1, RepoCap: 1, DigestAt: "18:00", Models: baseModels()}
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
	if err := validateRepoPaths(g.Repos); err != nil {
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

// Models maps roles to pinned model ids, <provider>:<model> such as
// "claude:claude-opus-5-5"; the provider picks the agent backend.
type Models struct {
	Backend           string    `toml:"backend"`
	Plan              ModelList `toml:"plan"`
	Implement         ModelList `toml:"implement"`
	ImplementAdvanced ModelList `toml:"implement_advanced"`
	Review            ModelList `toml:"review"`
	Helper            ModelList `toml:"helper"`
	// Refine, Audit and Retro take plan's list when the config leaves them
	// out (planFollowers).
	Refine ModelList `toml:"refine"`
	Audit  ModelList `toml:"audit"`
	Retro  ModelList `toml:"retro"`
}

// roles are the models keys with their field, for the defaults and the checks.
func (m *Models) roles() []struct {
	key  string
	list *ModelList
} {
	return []struct {
		key  string
		list *ModelList
	}{
		{"plan", &m.Plan}, {"implement", &m.Implement}, {"implement_advanced", &m.ImplementAdvanced},
		{"review", &m.Review}, {"helper", &m.Helper},
		{"refine", &m.Refine}, {"audit", &m.Audit}, {"retro", &m.Retro},
	}
}

// planFollowers fills each of refine, audit and retro the config left out
// with plan's list.
func (m *Models) planFollowers() {
	for _, l := range []*ModelList{&m.Refine, &m.Audit, &m.Retro} {
		if *l == nil {
			*l = m.Plan
		}
	}
}

// Roles yields each models key with its pinned ids.
func (m *Models) Roles() iter.Seq2[string, ModelList] {
	return func(yield func(string, ModelList) bool) {
		for _, r := range m.roles() {
			if !yield(r.key, *r.list) {
				return
			}
		}
	}
}

// Uses reports whether a role's list names a model of provider.
func (m *Models) Uses(provider string) bool {
	for _, r := range m.roles() {
		for _, id := range *r.list {
			if p, _ := agentrun.Split(id); p == provider {
				return true
			}
		}
	}
	return false
}

// check rejects a backend other than claude and a model with no provider.
func (m *Models) check() error {
	if m.Backend != "claude" {
		return fmt.Errorf("models.backend: %q is not supported; the provider now comes from each model's prefix, so use \"claude\" or drop the key", m.Backend)
	}
	for _, r := range m.roles() {
		if len(*r.list) == 0 {
			return fmt.Errorf("models.%s: no model", r.key)
		}
		for _, id := range *r.list {
			if p, model := agentrun.Split(id); p == "" || model == "" {
				return fmt.Errorf("models.%s: %q has no provider; write it as <provider>:<model id>, such as \"claude:claude-opus-5-5\"", r.key, id)
			}
			if err := checkEffort(id); err != nil {
				return fmt.Errorf("models.%s: %w", r.key, err)
			}
		}
	}
	return nil
}

// checkEffort rejects an effort, after "@" in a pinned id, that the id's
// provider does not take.
func checkEffort(id string) error {
	if !strings.Contains(id, "@") {
		return nil
	}
	p, _ := agentrun.Split(id)
	e, levels := agentrun.Effort(id), agentrun.Efforts[p]
	switch {
	case len(levels) == 0:
		return fmt.Errorf("%q sets an effort, and %s takes none; drop the @%s", id, p, e)
	case !slices.Contains(levels, e):
		return fmt.Errorf("%q: %s takes the efforts %s", id, p, strings.Join(levels, ", "))
	}
	return nil
}

// ModelList decodes from a single string or a list of strings.
type ModelList []string

// UnmarshalTOML accepts "claude:claude-opus-5-5" or a list of such ids.
func (m *ModelList) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case string:
		*m = ModelList{x}
	case []any:
		out := ModelList{}
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("want model ids, got %T", e)
			}
			out = append(out, s)
		}
		*m = out
	default:
		return fmt.Errorf("want a model id or a list of them, got %T", v)
	}
	return nil
}

// First is the model of a role that runs one model (plan, helper).
func (m ModelList) First() string {
	if len(m) == 0 {
		return ""
	}
	return m[0]
}

// The Claude models the factory names, as <provider>:<model id>.
const (
	Opus   = "claude:claude-opus-5-5"
	Fable  = "claude:claude-fable-5-2"
	Sonnet = "claude:claude-sonnet-5-5"
	Haiku  = "claude:claude-haiku-5-5"
)

// DefaultModels are the models of a config with no [models] table.
func DefaultModels() Models {
	m := baseModels()
	m.planFollowers()
	return m
}

// baseModels are the defaults a config is read over: without the keys that
// follow plan, so they follow the config's plan.
func baseModels() Models {
	return Models{
		Backend:           "claude",
		Plan:              ModelList{Opus},
		Implement:         ModelList{Opus},
		ImplementAdvanced: ModelList{Fable},
		Review:            ModelList{Opus + "@high"},
		Helper:            ModelList{Haiku},
	}
}

// decodeFile decodes a TOML file into v and fails on a key v has no field
// for: the decoder would drop it, so a misspelt or renamed key would stop
// applying without a word.
func decodeFile(path string, v any) error {
	md, err := toml.DecodeFile(path, v)
	if err != nil {
		return err
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		names := make([]string, len(keys))
		for i, k := range keys {
			names[i] = k.String()
		}
		return fmt.Errorf("unknown key %s", strings.Join(names, ", "))
	}
	return nil
}

// Control is the dispatcher's control state: what `factory pause` and
// `resume` set, and the usage-limit pauses. It is the only state the factory
// keeps outside beads and git, and it is a switch, not a record of work.
type Control struct {
	Paused bool `json:"paused"`
	// Limits are the usage limits, by quota scope (see Limit). The old
	// limit_until key held one time for every provider and is ignored.
	Limits map[string]Limit `json:"limits,omitempty"`
	// Refine lists the repos `factory refine` asked a refinement round for;
	// the dispatcher clears a repo when it starts the round.
	Refine []string `json:"refine,omitempty"`
	// Audit lists the checkout paths of the repos `factory audit` asked a
	// code audit for; the dispatcher clears a repo when it starts the audit.
	Audit []string `json:"audit,omitempty"`
}

// Limit is a usage limit on one quota scope: a provider ("claude"), or one
// quota of it ("agy:Gemini Models"). Until it resets, no run on a model the
// scope covers starts.
type Limit struct {
	Until time.Time `json:"until"`
	// Model is the pinned id of the model that hit the limit: the one that
	// probes whether it still holds.
	Model string `json:"model,omitempty"`
	// Models are the provider's ids of the models the quota covers (see
	// agentrun.InQuota); none for a scope that is the whole provider.
	Models []string `json:"models,omitempty"`
}

// UnmarshalJSON also reads a bare time, as control files written when limits
// were keyed by provider hold: a limit on the whole provider.
func (l *Limit) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		*l = Limit{}
		return json.Unmarshal(b, &l.Until)
	}
	type plain Limit
	return json.Unmarshal(b, (*plain)(l))
}

// ControlFile is where the control state is kept. The dispatcher takes it as
// a value so that tests can each keep their own.
type ControlFile string

// DefaultControl is state.json in Home.
func DefaultControl() ControlFile { return ControlFile(filepath.Join(Home(), "state.json")) }

// LoadControl reads the control state from DefaultControl.
func LoadControl() (*Control, error) { return DefaultControl().Load() }

// UpdateControl changes the control state in DefaultControl.
func UpdateControl(f func(*Control)) (*Control, error) { return DefaultControl().Update(f) }

// Load reads the control state. Missing: running. The cap key that files
// written before the cap moved to the config hold is ignored.
func (p ControlFile) Load() (*Control, error) {
	b, err := os.ReadFile(string(p))
	if errors.Is(err, fs.ErrNotExist) {
		return &Control{}, nil
	}
	if err != nil {
		return nil, err
	}
	var c *Control
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if c == nil {
		return nil, fmt.Errorf("%s: expected a control object", p)
	}
	return c, nil
}

// lock takes the exclusive lock that serializes writes to the control state,
// across goroutines and processes: each call opens its own descriptor.
func (p ControlFile) lock(ctx context.Context) (unlock func(), err error) {
	f, err := filelock.LockContext(ctx, string(p)+".lock")
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

// Save writes the control state atomically, under the control lock.
func (p ControlFile) Save(c *Control) error {
	unlock, err := p.lock(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	return p.save(c)
}

// save writes the control state; the caller holds the control lock.
func (p ControlFile) save(c *Control) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := string(p) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, string(p))
}

// Update loads, changes and saves the control state under the control lock,
// so concurrent updates from this or another process lose nothing.
func (p ControlFile) Update(f func(*Control)) (*Control, error) {
	return p.UpdateContext(context.Background(), f)
}

// UpdateContext stops waiting for the control lock when ctx ends.
func (p ControlFile) UpdateContext(ctx context.Context, f func(*Control)) (*Control, error) {
	unlock, err := p.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, err := p.Load()
	if err != nil {
		return nil, err
	}
	f(c)
	return c, p.save(c)
}

// DigestTime parses digest_at for the given day in local time.
func (g *Global) DigestTime(day time.Time) (time.Time, bool) {
	s := strings.TrimSpace(g.DigestAt)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("15:04", s, day.Location())
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, day.Location()), true
}
