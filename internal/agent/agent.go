// Package agent starts headless agent runs. The dispatcher only knows the
// Backend interface: start an agent with this model and prompt in this
// directory, and say how it exited. Claude, Agy and Codex are its adapters.
package agent

import (
	"cmp"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/sh"
)

// Spec is one run to start.
type Spec struct {
	Dir    string // working directory
	Model  string // the provider's model id, without the provider prefix
	Effort string // the reasoning effort, one of agentrun.Efforts for the provider; "" for its default
	Skill  string // the factory skill to run, e.g. "implement-bead"; "" sends Prompt as it is
	Prompt string // the skill's arguments, or the whole prompt when Skill is ""
	// Review is a commit: a container run that is not a resume first runs
	// the provider's built-in code review of the changes from it to HEAD,
	// which leaves its report in container.ReviewReport for the skill.
	Review       string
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
	// Confined runs (the judgment evals, agy's helper) run on the host with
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
	// Sandbox confines an interactive session on the host; Interactive
	// refuses a session without one.
	Sandbox *Sandbox
	// MCP are an interactive session's MCP servers, by name: each one's
	// command line. They run outside the sandbox.
	MCP map[string][]string
	// Subagents are the only subagents an interactive session may start, by
	// name. Each has only its own Tools: no MCP server and no subagent of
	// its own. A session with none starts no subagent.
	Subagents map[string]Subagent
}

// Subagent is a subagent an interactive session may hand a task to; it
// reports back to the session. Its shell is in the session's sandbox.
type Subagent struct {
	Description string // when the session should use it
	Prompt      string // its system prompt
	Tools       []string
}

// Sandbox confines an interactive session that runs on the host, in Claude
// Code's sandbox: its shell reads only Dir and Read, writes nothing outside
// the temp directory, and has no network; its file tools see only Dir.
type Sandbox struct {
	Read []string // more paths the shell may read, such as git's config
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
	// Ask runs a short one-shot prompt with no tools and returns the answer
	// (the digest and other helper jobs). With a JSON Schema, the answer is
	// the provider's structured output for it, which the provider checks
	// against the schema; without, the model's text.
	Ask(ctx context.Context, dir, model, prompt, schema string) (string, error)
	// Probe returns nil only when the provider confirms s.Model can run.
	// A *agentrun.LimitError means the limit holds. Any other error means
	// the probe was inconclusive.
	Probe(ctx context.Context, s Spec) error
	// Interactive builds the command for a session the lead talks to in the
	// terminal, started in s.Dir with s.Env, its skill and prompt. The caller
	// connects the terminal and runs it. errors.Is finds
	// errors.ErrUnsupported when the provider has no such session.
	Interactive(s Spec) (*exec.Cmd, error)
}

// ProbeContained reports whether provider's Probe asks in a container:
// agy is signed in only in containers.
func ProbeContained(provider string) bool { return provider == "agy" }

// A provider can exit successfully without finishing its probe turn.
func checkProbe(cmd string, r agentrun.Result, out []byte, err error) error {
	if limit, ok := errors.AsType[*agentrun.LimitError](r.Err); ok {
		return limit
	}
	if err = cmp.Or(err, r.Err); err == nil {
		switch {
		case r.IsError:
			err = errors.New("provider rejected the probe")
		case strings.TrimSpace(r.Text) == "":
			err = errors.New("no final response to the probe")
		default:
			return nil
		}
	}
	return &sh.Error{Cmd: cmd, Err: err, Stderr: string(out)}
}

// Backends returns a backend for each provider this build supports, keyed by
// the provider prefix of a pinned model id (see agentrun.Split). The dispatcher and the
// judgment evals both take theirs from here, so a new adapter reaches both.
func Backends() map[string]Backend {
	return map[string]Backend{"claude": &Claude{}, "agy": &Agy{}, "codex": &Codex{}}
}
