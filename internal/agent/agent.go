// Package agent starts headless agent runs. The dispatcher only knows the
// Backend interface: start an agent with this model and prompt in this
// directory, and say how it exited. Claude, Agy and Codex are its adapters.
package agent

import (
	"context"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// Spec is one run to start.
type Spec struct {
	Meter  *agentrun.Result // counters for a quota probe that spends tokens
	Dir    string           // working directory
	Model  string           // the provider's model id, without the provider prefix
	Effort string           // reasoning effort accepted by the provider, "" for its default
	Skill  string           // the factory skill to run, e.g. "implement-bead"; "" sends Prompt as it is
	Prompt string           // the skill's arguments, or the whole prompt when Skill is ""
	// Review is a commit: a container run that is not a resume first runs
	// the provider's built-in code review of the changes from it to HEAD,
	// which leaves its report in container.ReviewReport for the skill.
	Review       string
	SessionID    string   // the session to resume; for a new one the adapter may take it or pick its own
	Resume       bool     // resume SessionID instead of creating it
	ephemeral    bool     // disposable helper or quota probe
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
	// Confined runs (judgment evals and helpers) run on the host with
	// only the built-in tools in Tools and no MCP server, and refuse anything
	// AllowedTools does not name instead of asking.
	Confined     bool
	Tools        []string
	SystemPrompt string // appended to the agent's system prompt
	// Container is where a run that is not confined runs; Start refuses such
	// a run without one. Dir, AddDirs and the tool lists do not apply to it.
	// agy's prompt still takes its skill from PluginDir, naming the image's
	// paths. A confined run runs on the host and ignores it.
	Container *Container
	// MCP are a live session's MCP servers, by name: each one's command
	// line, run in the session's container.
	MCP map[string][]string
	// Subagents are subagents a live session may hand a task to, by name,
	// besides Claude Code's own.
	Subagents map[string]Subagent
}

// Subagent is a subagent a live session may hand a task to; it reports back
// to the session and runs in its container, with every tool but
// DisallowedTools.
type Subagent struct {
	Description     string   `json:"description"` // when the session should use it
	Prompt          string   `json:"prompt"`      // its system prompt
	DisallowedTools []string `json:"disallowedTools,omitempty"`
}

// Run is a started run.
type Run interface {
	Wait() agentrun.Result // blocks until the run exits
	Kill()                 // stops the run and everything it started
	PID() int
}

// Backend starts runs of one provider.
type Backend interface {
	Start(ctx context.Context, s Spec) (Run, error)
	// Parse reads how a run ended from its log, for a run this process did
	// not start (left by a restart).
	Parse(logPath string, now time.Time) agentrun.Result
	// Ask runs a confined one-shot prompt for the digest and other helpers.
	Ask(ctx context.Context, q Query) (string, error)
	// Probe returns nil only when the provider confirms s.Model can run.
	// A *agentrun.LimitError means the limit holds. Any other error means
	// the probe was inconclusive.
	Probe(ctx context.Context, s Spec) error
}

// ProbeContained reports whether provider's Probe asks in a container:
// agy is signed in only in containers.
func ProbeContained(provider string) bool { return provider == "agy" }

// Backends returns a backend for each provider this build supports, keyed by
// the provider prefix of a pinned model id (see agentrun.Split). The dispatcher and the
// judgment evals both take theirs from here, so a new adapter reaches both.
func Backends() map[string]Backend {
	return map[string]Backend{"claude": &Claude{}, "agy": &Agy{}, "codex": &Codex{}}
}
