package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/sh"
)

// Claude runs Claude Code headless: claude -p.
type Claude struct {
	Bin string // default "claude"
}

func (c *Claude) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "claude"
}

// prompt is what Claude Code is started with: the skill as a slash command
// of the factory plugin, followed by its arguments.
func prompt(s Spec) string {
	if s.Skill == "" {
		return s.Prompt
	}
	if s.Prompt == "" {
		return "/factory:" + s.Skill
	}
	return "/factory:" + s.Skill + " " + s.Prompt
}

// InteractiveArgs builds the command line for a session the lead talks to in
// the terminal, starting with s's skill and prompt. It runs in restricted
// mode, so no user, project or local settings, MCP servers or plugins but
// s's apply and the file tools stay in s.Dir; with s.Sandbox, in Claude
// Code's sandbox, which it refuses to start without. Only the plugin,
// model, tools, MCP servers, subagents and sandbox of s apply. Auto mode decides what
// is left to ask: the sandbox, not a prompt, is the boundary.
func (c *Claude) InteractiveArgs(s Spec) ([]string, error) {
	tools := s.Tools
	if len(s.Subagents) > 0 {
		tools = append(slices.Clone(tools), "Agent")
	}
	args := []string{"--model", s.Model, "--restricted", "--strict-mcp-config", "--permission-mode", "auto",
		"--tools", strings.Join(tools, ",")}
	if s.SessionID != "" {
		args = append(args, "--session-id", s.SessionID)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	if len(s.Subagents) > 0 {
		agents, err := sessionAgents(s)
		if err != nil {
			return nil, err
		}
		args = append(args, "--agents", agents, "--agent", sessionAgent)
	}
	if s.PluginDir != "" {
		args = append(args, "--plugin-dir", s.PluginDir)
	}
	if s.Sandbox != nil {
		settings, err := sandboxSettings(s.Dir, s.Sandbox)
		if err != nil {
			return nil, err
		}
		args = append(args, "--settings", settings)
	}
	if len(s.MCP) > 0 {
		servers := map[string]any{}
		for name, argv := range s.MCP {
			if len(argv) == 0 {
				return nil, fmt.Errorf("MCP server %s has no command", name)
			}
			servers[name] = map[string]any{"type": "stdio", "command": argv[0], "args": argv[1:]}
		}
		b, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return nil, err
		}
		args = append(args, "--mcp-config", string(b))
	}
	if s.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", s.SystemPrompt)
	}
	if len(s.AllowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(s.AllowedTools, ","))
	}
	// The prompt goes after "--": --allowedTools otherwise swallows it.
	return append(args, "--", prompt(s)), nil
}

// sessionAgent is the agent an interactive session with subagents runs as:
// Claude Code starts only the subagents an agent's tools name, as
// Agent(<name>, ...), so none of its built-in ones, which have every tool.
// Its empty prompt keeps Claude Code's own system prompt.
const sessionAgent = "factory-session"

// sessionAgents is the --agents of a session with subagents: each of
// s.Subagents with only its own tools, and sessionAgent with s's tools, its
// MCP servers' and the subagents. A subagent with no tools is refused, since
// Claude Code gives one every tool, the MCP servers' included.
func sessionAgents(s Spec) (string, error) {
	type def struct {
		Description string   `json:"description"`
		Prompt      string   `json:"prompt"`
		Tools       []string `json:"tools"`
	}
	agents := map[string]def{}
	var names []string
	for name, a := range s.Subagents {
		if name == sessionAgent {
			return "", fmt.Errorf("subagent %s: the session's own name", name)
		}
		if len(a.Tools) == 0 {
			return "", fmt.Errorf("subagent %s has no tools", name)
		}
		agents[name] = def(a)
		names = append(names, name)
	}
	slices.Sort(names)
	tools := slices.Clone(s.Tools)
	for name := range s.MCP {
		tools = append(tools, "mcp__"+name)
	}
	slices.Sort(tools[len(s.Tools):])
	tools = append(tools, "Agent("+strings.Join(names, ", ")+")")
	agents[sessionAgent] = def{"The session the lead started.", "", tools}
	b, err := json.Marshal(agents)
	return string(b), err
}

// sandboxSettings is Claude Code settings that run every shell command of a
// session in dir in the sandbox, or not at all: it reads dir and sb.Read
// and nothing else of the home directory, writes nothing in dir, and has
// no network. A sandboxed command runs without asking.
func sandboxSettings(dir string, sb *Sandbox) (string, error) {
	b, err := json.Marshal(map[string]any{"sandbox": map[string]any{
		"enabled":                  true,
		"failIfUnavailable":        true,
		"allowUnsandboxedCommands": false,
		"autoAllowBashIfSandboxed": true,
		"filesystem": map[string]any{
			"denyRead":  []string{"~/"},
			"allowRead": append([]string{dir}, sb.Read...),
			"denyWrite": []string{dir},
		},
	}})
	return string(b), err
}

// Interactive is Claude Code started with InteractiveArgs, on the host: a
// session with no sandbox is refused.
func (c *Claude) Interactive(s Spec) (*exec.Cmd, error) {
	if s.Sandbox == nil {
		return nil, errUncontained
	}
	bin, err := exec.LookPath(c.bin())
	if err != nil {
		return nil, err
	}
	args, err := c.InteractiveArgs(s)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(), s.Env...)
	return cmd, nil
}

// Args builds the command line for a confined run on the host: nobody can
// answer a prompt, so it refuses instead of asking.
func (c *Claude) Args(s Spec) []string {
	var dirs, perms, tools []string
	if s.PluginDir != "" {
		dirs = append(dirs, "--plugin-dir", s.PluginDir)
	}
	for _, d := range s.AddDirs {
		dirs = append(dirs, "--add-dir", d)
	}
	if s.Confined {
		perms = []string{"--tools", strings.Join(s.Tools, ","), "--permission-mode", "dontAsk", "--strict-mcp-config"}
	}
	if len(s.DisallowedTools) > 0 {
		tools = append(tools, "--disallowedTools", strings.Join(s.DisallowedTools, ","))
	}
	if len(s.AllowedTools) > 0 {
		tools = append(tools, "--allowedTools", strings.Join(s.AllowedTools, ","))
	}
	return claudeArgs(s, dirs, perms, tools)
}

// claudeArgs is the claude -p command line of a run, with what differs
// between a host and a container run put in its place: dirs after the
// session flags, perms before the system prompt and tools after it.
func claudeArgs(s Spec, dirs, perms, tools []string) []string {
	args := []string{"-p", "--model", s.Model, "--output-format", "stream-json", "--verbose"}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	switch {
	case s.ephemeral:
		args = append(args, "--no-session-persistence")
	case s.Resume:
		args = append(args, "--resume", s.SessionID)
	case s.SessionID != "":
		args = append(args, "--session-id", s.SessionID)
	}
	args = append(args, dirs...)
	if s.JSONSchema != "" {
		args = append(args, "--json-schema", s.JSONSchema)
	}
	if s.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(s.MaxTurns))
	}
	args = append(args, perms...)
	if s.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", s.SystemPrompt)
	}
	args = append(args, tools...)
	// The prompt goes after "--": --allowedTools otherwise swallows it.
	return append(args, "--", prompt(s))
}

// Start launches the run and writes its pid file. A new run gets a session
// id chosen here unless s names one, so the result has it even when the run
// dies before its log does. A run that is not confined starts in its
// Container; a confined one on the host.
func (c *Claude) Start(ctx context.Context, s Spec) (Run, error) {
	in, err := placed(s)
	if err != nil {
		return nil, err
	}
	if !s.Resume && s.SessionID == "" {
		s.SessionID = NewSessionID()
	}
	if in {
		s.SystemPrompt = strings.TrimSpace(s.SystemPrompt + "\n\n" + ContainerNote)
		ctr := *s.Container
		return startIn(ctx, s, claudeCmd(s), claudeVars, claudeAuth(&ctr), ctr.checkClaudeAuth, parseLog)
	}
	return start(c.bin(), c.Args(s), s, append(os.Environ(), s.Env...), parseLog, "")
}

// claudeVars are set in a container run's container. Claude Code keeps its
// sessions in the run volume, so a later run's --resume finds them.
var claudeVars = []string{"CLAUDE_CONFIG_DIR=" + container.WorkDir + "/.claude-config"}

// claudeCmd is the command a container run starts: claude -p with the
// image's plugin and every permission, since the container is the boundary.
// Its credentials are the sign-in volume's token only.
func claudeCmd(s Spec) []string {
	cmd := append([]string{"claude"}, claudeArgs(s, []string{"--plugin-dir", container.PluginDir}, []string{"--permission-mode", "bypassPermissions"}, nil)...)
	if reviews(s) {
		cmd = container.AfterReview(claudeReview(s), claudeReport, cmd...)
	}
	return container.WithClaudeToken(cmd...)
}

const claudeReport = `last(inputs | select(.type == "result")) | select(.is_error == false) | .result | strings`

// claudeReview uses a disposable session for Claude Code's built-in review.
func claudeReview(s Spec) []string {
	cmd := []string{"claude", "-p", "--model", s.Model, "--output-format", "stream-json", "--verbose", "--permission-mode", "bypassPermissions",
		"--no-session-persistence"}
	if s.Effort != "" {
		cmd = append(cmd, "--effort", s.Effort)
	}
	// A bare SHA asks Claude to review that commit itself.
	return append(cmd, "--", "/code-review high "+s.Review+"...HEAD")
}

// claudeAuth mounts c's sign-in volume read-only where claudeCmd reads it.
func claudeAuth(c *Container) []container.SubpathMount {
	if c.ClaudeAuth == "" {
		return nil
	}
	return []container.SubpathMount{{Volume: c.ClaudeAuth, Target: container.ClaudeAuthTarget, ReadOnly: true}}
}

// ClaudeSignIn says how the lead signs Claude in, in its sign-in volume.
const ClaudeSignIn = "sign in with `factory login claude`"

// checkClaudeAuth refuses a run with no sign-in volume, or one that does
// not exist: docker would make it, empty.
func (c *Container) checkClaudeAuth(ctx context.Context) error {
	if c.ClaudeAuth == "" {
		return errors.New("a claude run in a container needs the sign-in volume, and this one names none: " + ClaudeSignIn)
	}
	ok, err := container.Docker{}.VolumeExists(ctx, c.ClaudeAuth)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("claude sign-in volume %s does not exist: %s", c.ClaudeAuth, ClaudeSignIn)
	}
	return nil
}

// ContainerArgs is the docker command line of a run in the container name.
func (c *Claude) ContainerArgs(s Spec, name string) ([]string, error) {
	return dockerArgs(s, name, claudeCmd(s), claudeVars, claudeAuth(s.Container))
}

// Parse reads a run's stream-json log.
func (c *Claude) Parse(logPath string, now time.Time) agentrun.Result {
	var r agentrun.Result
	parseLog(logPath, &r, now)
	return r
}

func (c *Claude) Ask(ctx context.Context, q Query) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := sh.Command(ctx, c.bin(), c.Args(q.spec())...)
	return q.run(ctx, cmd, "claude -p (helper)", func(in io.Reader, r *agentrun.Result) {
		parseClaudeLogFrom(in, 0, r, time.Now())
	})
}

func (c *Claude) Probe(ctx context.Context, s Spec) error {
	return probe(ctx, c, s, time.Minute)
}

// NewSessionID is a random UUID, the form Claude Code takes for a session id.
func NewSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
