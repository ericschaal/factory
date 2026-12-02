// Package config reads the factory's two config files: the global one in the
// factory home (repos, caps, auto-merge, digest, Telegram) and the per-repo
// .factory/config.toml (documented in config.example.toml).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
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
	// "ready to merge" until Eric merges the PR by hand.
	AutoMerge bool `toml:"auto_merge"`
	// Local time for the daily digest, "HH:MM". Empty turns it off.
	DigestAt string `toml:"digest_at"`
	Telegram struct {
		ChatID int64 `toml:"chat_id"`
	} `toml:"telegram"`
	Repos []RepoEntry `toml:"repo"`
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
	if _, err := toml.DecodeFile(p, g); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if g.RepoCap < 1 {
		g.RepoCap = 1
	}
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
	defer f.Close()
	_, err = fmt.Fprintf(f, "\n[[repo]]\npath = %q\n", path)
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

// Models maps roles to model ids.
type Models struct {
	Backend        string `toml:"backend"`
	Plan           string `toml:"plan"`
	Implement      string `toml:"implement"`
	ImplementRetry string `toml:"implement_retry"`
	// Review is a list for older configs; the first entry reviews.
	Review ModelList `toml:"review"`
	Helper string    `toml:"helper"`
}

// ModelList decodes from a single string or a list of strings.
type ModelList []string

// UnmarshalTOML accepts "opus" or ["opus", "fable"].
func (m *ModelList) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case string:
		*m = ModelList{x}
	case []any:
		out := ModelList{}
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("models.review: want strings, got %T", e)
			}
			out = append(out, s)
		}
		*m = out
	default:
		return fmt.Errorf("models.review: want a string or a list, got %T", v)
	}
	return nil
}

// DefaultRepo returns the defaults documented in config.example.toml.
func DefaultRepo() *Repo {
	r := &Repo{}
	r.Repo.DefaultBranch = "main"
	r.Review.MaxRounds = 3
	r.Models = Models{
		Backend:        "claude",
		Plan:           "opus",
		Implement:      "opus",
		ImplementRetry: "opus",
		Review:         ModelList{"opus"},
		Helper:         "haiku",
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
	md, err := toml.DecodeFile(RepoConfigPath(repo), r)
	if err != nil {
		return nil, err
	}
	if !md.IsDefined("models", "review") {
		r.Models.Review = DefaultRepo().Models.Review
	}
	if r.Review.MaxRounds < 1 {
		r.Review.MaxRounds = 3
	}
	return r, nil
}

// Control is the dispatcher's control state: what `factory pause`, `resume`
// and `cap` set, and the usage-limit pause. It is the only state the factory
// keeps outside beads and git, and it is a switch, not a record of work.
type Control struct {
	Cap        int       `json:"cap"`
	Paused     bool      `json:"paused"`
	LimitUntil time.Time `json:"limit_until,omitempty"`
	// Refine lists the repos `factory refine` asked a refinement round for;
	// the dispatcher clears a repo when it starts the round.
	Refine []string `json:"refine,omitempty"`
}

func controlPath() string { return filepath.Join(Home(), "state.json") }

// LoadControl reads the control state. Missing: cap 1, running.
func LoadControl() (*Control, error) {
	c := &Control{Cap: 1}
	b, err := os.ReadFile(controlPath())
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", controlPath(), err)
	}
	if c.Cap < 0 {
		c.Cap = 0
	}
	return c, nil
}

// SaveControl writes the control state atomically.
func SaveControl(c *Control) error {
	if err := os.MkdirAll(Home(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := controlPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, controlPath())
}

// UpdateControl loads, changes and saves the control state.
func UpdateControl(f func(*Control)) (*Control, error) {
	c, err := LoadControl()
	if err != nil {
		return nil, err
	}
	f(c)
	return c, SaveControl(c)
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
