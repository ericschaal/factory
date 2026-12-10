// Package config reads the factory's two config files: the global one in the
// factory home (repos, caps, auto-merge, digest, Telegram) and the per-repo
// .factory/config.toml (documented in config.example.toml).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/filelock"
)

// Home is the factory's own folder: global config, control state, the lock.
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

// Global is ~/.factory/config.toml.
type Global struct {
	// Per-repo cap on concurrent runs. The global cap lives in the control
	// state, so `factory cap N` can change it while the dispatcher runs.
	RepoCap int `toml:"repo_cap"`
	// Merge on a merge verdict. Off: the bead waits at stage:merge as
	// "ready to merge" until the lead merges the PR by hand.
	AutoMerge bool `toml:"auto_merge"`
	// Local time for the daily digest, "HH:MM". Empty turns it off.
	DigestAt string `toml:"digest_at"`
	// The GitHub repo ("owner/name") of the registered repo whose backlog
	// takes the daily retro's findings, as beads. Empty turns the retro off.
	RetroIssues string `toml:"retro_issues"`
	Telegram    struct {
		ChatID int64 `toml:"chat_id"`
	} `toml:"telegram"`
	Containers Containers  `toml:"containers"`
	Repos      []RepoEntry `toml:"repo"`
}

// Containers is how agent runs get their containers (docs/containers.md).
type Containers struct {
	// Mirrors holds each repo's bare mirror, the one host folder runs see:
	// on a Mac the factory Colima profile shares exactly this folder.
	Mirrors string `toml:"mirrors"`
	// ClaudeEnvFile holds CLAUDE_CODE_OAUTH_TOKEN=..., Claude's sign-in.
	ClaudeEnvFile string `toml:"claude_env_file"`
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
	if c.ClaudeEnvFile == "" {
		c.ClaudeEnvFile = filepath.Join(home, ".config", "factory", "claude-oauth-token")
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
}

const globalTemplate = `# factory global settings. Repos are added by ` + "`factory init` / `factory add`" + `.

# Concurrent runs per repo. The global cap is set with ` + "`factory cap N`" + `.
repo_cap = 1
# Merge on a merge verdict. Off: the bead waits as "ready to merge" until you
# merge the PR yourself.
auto_merge = false
# Local time for the daily digest. Empty turns it off.
digest_at = "18:00"
# The daily retro reads every repo's event log for friction that recurs and
# files it as beads in the backlog of the registered repo whose GitHub repo
# ("owner/name") this names, for refinement to shape. Only that repo's own
# beads are named; other repos show as counts. Empty turns it off.
retro_issues = ""

[containers]
# Agent runs run in containers (docs/containers.md). These are the defaults.
# mirrors = "~/.factory/mirrors"   # absolute path; the only host folder runs see
# claude_env_file = "~/.config/factory/claude-oauth-token"   # CLAUDE_CODE_OAUTH_TOKEN=...
# agy_auth_volume = "factory-agy-gemini"   # docker volume with a signed-in ~/.gemini
# codex_auth_volume = "factory-codex-auth"   # docker volume with a signed-in Codex's auth.json
# cpus = 4
# memory = "8g"
# pids = 4096

[telegram]
# Your own chat id. The bot token lives in the keychain:
#   security add-generic-password -s factory-telegram -a bot -w <token>
chat_id = 0
`

// GlobalPath is the global config file.
func GlobalPath() string { return filepath.Join(Home(), "config.toml") }

// LoadGlobal reads the global config, writing the template first if there is none.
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
	g := &Global{RepoCap: 1, DigestAt: "18:00"}
	if err := decodeFile(p, g); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if g.RepoCap < 1 {
		g.RepoCap = 1
	}
	g.Containers.defaults()
	return g, nil
}

// AddRepo registers a repo path in the global config, appending to the file so
// comments and hand edits survive. It does nothing if the path is registered.
func AddRepo(path string) (bool, error) {
	g, err := LoadGlobal()
	if err != nil {
		return false, err
	}
	for _, r := range g.Repos {
		if filepath.Clean(r.Path) == filepath.Clean(path) {
			return false, nil
		}
	}
	f, err := os.OpenFile(GlobalPath(), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return false, err
	}
	_, err = fmt.Fprintf(f, "\n[[repo]]\npath = %q\n", path)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err == nil, err
}

// Repo is a repo's .factory/config.toml. Keys match config.example.toml.
type Repo struct {
	Repo struct {
		DefaultBranch  string   `toml:"default_branch"`
		MergeMethods   []string `toml:"merge_methods"`
		RequiredChecks []string `toml:"required_checks"`
	} `toml:"repo"`
	Commands struct {
		Setup string `toml:"setup"`
		Test  string `toml:"test"`
	} `toml:"commands"`
	Review struct {
		MaxRounds int `toml:"max_rounds"`
	} `toml:"review"`
	Models Models `toml:"models"`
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
		}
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

// DefaultRepo returns the defaults documented in config.example.toml.
func DefaultRepo() *Repo {
	r := &Repo{}
	r.Repo.DefaultBranch = "main"
	r.Review.MaxRounds = 3
	r.Models = Models{
		Backend:           "claude",
		Plan:              ModelList{"claude:claude-opus-5-5"},
		Implement:         ModelList{"claude:claude-opus-5-5"},
		ImplementAdvanced: ModelList{"claude:claude-fable-5-2"},
		Review:            ModelList{"claude:claude-opus-5-5"},
		Helper:            ModelList{"claude:claude-haiku-5-5"},
	}
	return r
}

// RepoConfigPath is the repo's config file.
func RepoConfigPath(repo string) string {
	return filepath.Join(repo, ".factory", "config.toml")
}

// LoadRepo reads the repo's config over the defaults. A missing file is an error:
// the dispatcher only works on repos that went through `factory init`.
func LoadRepo(repo string) (*Repo, error) {
	r := DefaultRepo()
	if err := decodeFile(RepoConfigPath(repo), r); err != nil {
		return nil, fmt.Errorf("%s: %w", RepoConfigPath(repo), err)
	}
	if err := r.Models.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", RepoConfigPath(repo), err)
	}
	if r.Review.MaxRounds < 1 {
		r.Review.MaxRounds = 3
	}
	return r, nil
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

// Control is the dispatcher's control state: what `factory pause`, `resume`
// and `cap` set, and the usage-limit pauses. It is the only state the factory
// keeps outside beads and git, and it is a switch, not a record of work.
type Control struct {
	Cap    int  `json:"cap"`
	Paused bool `json:"paused"`
	// Limits are the usage limits, by quota scope (see Limit). The old
	// limit_until key held one time for every provider and is ignored.
	Limits map[string]Limit `json:"limits,omitempty"`
	// Refine lists the repos `factory refine` asked a refinement round for;
	// the dispatcher clears a repo when it starts the round.
	Refine []string `json:"refine,omitempty"`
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

// Load reads the control state. Missing: cap 1, running.
func (p ControlFile) Load() (*Control, error) {
	c := &Control{Cap: 1}
	b, err := os.ReadFile(string(p))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if c.Cap < 0 {
		c.Cap = 0
	}
	return c, nil
}

// lock takes the exclusive lock that serializes writes to the control state,
// across goroutines and processes: each call opens its own descriptor.
func (p ControlFile) lock() (unlock func(), err error) {
	f, err := filelock.Lock(string(p) + ".lock")
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

// Save writes the control state atomically, under the control lock.
func (p ControlFile) Save(c *Control) error {
	unlock, err := p.lock()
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
	unlock, err := p.lock()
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
