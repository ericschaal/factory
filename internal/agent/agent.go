// Package agent starts headless agent runs. The dispatcher only knows the
// Backend interface: start an agent with this model and prompt in this
// directory, and say how it exited. Claude and Agy are its adapters.
package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// Split reads a pinned model id, <provider>:<model> such as
// "claude:claude-opus-5-5", into its provider and the provider's own model id.
// An id with no provider gives provider "".
func Split(id string) (provider, model string) {
	provider, model, ok := strings.Cut(id, ":")
	if !ok {
		return "", id
	}
	return provider, model
}

// Spec is one run to start.
type Spec struct {
	Dir          string   // working directory
	Model        string   // the provider's model id, without the provider prefix
	Skill        string   // the factory skill to run, e.g. "implement-bead"; "" sends Prompt as it is
	Prompt       string   // the skill's arguments, or the whole prompt when Skill is ""
	SessionID    string   // the session to resume; for a new one the adapter may take it or pick its own
	Resume       bool     // resume SessionID instead of creating it
	AddDirs      []string // more directories the agent may use
	AllowedTools []string
	// DisallowedTools are refused even when allowed, such as "Bash(git push:*)".
	DisallowedTools []string
	PluginDir       string
	JSONSchema      string   // the result's JSON Schema; "" for a run with no typed result
	MaxTurns        int      // ends a headless run after this many turns; 0 for no limit
	Env             []string // extra KEY=value
	LogPath         string   // the run's full output
	PIDPath         string   // where the process id is written while it runs
	// Confined runs have only the built-in tools in Tools and no MCP server,
	// and refuse anything AllowedTools does not name instead of asking.
	Confined     bool
	Tools        []string
	SystemPrompt string // appended to the agent's system prompt
}

// Result is how a run ended.
type Result struct {
	ExitCode  int
	SessionID string // the run's session, to resume it

	Model      string // the model the run used, from its log
	Text       string // the agent's final message
	Structured []byte // the typed result, nil if the run returned none
	IsError    bool
	// Err is why the run failed, when the adapter can tell: a *LimitError,
	// ErrSessionNotFound, or both joined. Callers test it with errors.As and
	// errors.Is.
	Err    error
	Killed bool  // stopped by Kill
	Usage  Usage // what every turn in the log used
}

// ErrSessionNotFound: the session to resume does not exist.
var ErrSessionNotFound = errors.New("the session to resume was not found")

// LimitError is a usage or rate limit that stopped a run or that a probe
// found.
type LimitError struct {
	// Quotas are the used-up quotas the limit is on; none when it is on
	// the whole provider.
	Quotas []Quota
	// Model is the model the provider reported the limit for, when it
	// names one, as Claude does; it does not narrow what the limit stops.
	Model string
	Reset time.Time // when the limit resets, zero if unknown
	Line  string    // the raw line the limit was read from
}

// Quota is one of a provider's usage quotas, shared by some of its models.
type Quota struct {
	Name   string
	Models []string // the provider's ids of the models it covers; see InQuota
}

// InQuota reports whether model, a provider's own id, is one of models: the
// same id, or one with a suffix, as gemini-4-neon-low is of gemini-4-neon.
func InQuota(model string, models []string) bool {
	return model != "" && slices.ContainsFunc(models, func(id string) bool {
		return id != "" && (model == id || strings.HasPrefix(model, id+"-"))
	})
}

func (e *LimitError) Error() string {
	msg := "usage limit"
	if len(e.Quotas) > 0 {
		names := make([]string, len(e.Quotas))
		for i, q := range e.Quotas {
			names[i] = q.Name
		}
		msg += " on " + strings.Join(names, ", ")
	} else if e.Model != "" {
		msg += " on " + e.Model
	}
	if !e.Reset.IsZero() {
		msg += " until " + e.Reset.Format(time.RFC3339)
	}
	if e.Line != "" {
		msg += ": " + e.Line
	}
	return msg
}

// Usage is what a run used, summed over every turn in its log.
type Usage struct {
	CostUSD    float64 `json:"cost_usd,omitempty"`
	Input      int64   `json:"input,omitempty"`
	Output     int64   `json:"output,omitempty"`
	CacheRead  int64   `json:"cache_read,omitempty"`
	CacheWrite int64   `json:"cache_write,omitempty"`
	// Unpriced: a turn was stopped before it reported its cost. CostUSD
	// leaves it out, and the tokens hold what its messages showed so far.
	Unpriced bool `json:"unpriced,omitempty"`
}

// Run is a started run.
type Run interface {
	Wait() Result // blocks until the run exits
	Kill()        // stops the run and everything it started
	PID() int
}

// Backend starts runs of one provider.
type Backend interface {
	Start(ctx context.Context, s Spec) (Run, error)
	// Parse reads how a run ended from its log, for a run this process did
	// not start (left by a restart).
	Parse(logPath string, now time.Time) Result
	// Ask runs a short one-shot prompt with no tools and returns the answer
	// (the digest and other helper jobs).
	Ask(ctx context.Context, dir, model, prompt string) (string, error)
	// Probe checks, as cheaply as the provider allows, whether model is at
	// its usage limit: errors.As finds a *LimitError in Result.Err when it is. An error means the
	// check itself failed and says nothing about the limit.
	Probe(ctx context.Context, model string) (Result, error)
}

// Backends returns a backend for each provider this build supports, keyed by
// the provider prefix of a pinned model id (see Split). The dispatcher and the
// judgment evals both take theirs from here, so a new adapter reaches both.
func Backends() map[string]Backend {
	return map[string]Backend{"claude": &Claude{}, "agy": &Agy{}}
}
