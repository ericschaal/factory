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
	"path/filepath"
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

// InteractiveArgs is the command a live session starts in its container
// (Interactive): Claude Code on the terminal, starting with s's skill and
// prompt, with the image's plugin and every permission, since the container
// is the boundary: no tool list, no sandbox and no prompt to answer. Of MCP
// servers it has s's only.
func (c *Claude) InteractiveArgs(s Spec) ([]string, error) {
	args := []string{"claude", "--model", s.Model, "--strict-mcp-config", "--permission-mode", "bypassPermissions"}
	if s.SessionID != "" {
		args = append(args, "--session-id", s.SessionID)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	if len(s.Subagents) > 0 {
		b, err := json.Marshal(s.Subagents)
		if err != nil {
			return nil, err
		}
		args = append(args, "--agents", string(b))
	}
	args = append(args, "--plugin-dir", container.PluginDir)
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
	// The prompt goes after "--": --mcp-config otherwise swallows it.
	return append(args, "--", prompt(s)), nil
}

// Interactive is the docker command that runs a live session, s, in the
// container name of s.Container, on this process's terminal when tty: there
// is no session on the host. The container has every sign-in s.Container
// holds, and the caller removes it by name however the session ends
// (PrepareSession, EndSession).
func (c *Claude) Interactive(s Spec, name string, tty bool) (*exec.Cmd, error) {
	if s.Container == nil {
		return nil, errUncontained
	}
	args, err := c.InteractiveArgs(s)
	if err != nil {
		return nil, err
	}
	ctr := s.Container
	cmd, vars, mounts := ctr.others("claude", container.WithClaudeToken(args...), claudeVars, claudeAuth(ctr))
	var names []string
	for _, kv := range vars {
		k, _, _ := strings.Cut(kv, "=")
		names = append(names, k)
	}
	attach := "stdin"
	if tty {
		attach = "tty"
	}
	docker, err := container.AgentArgs(container.Agent{RunID: ctr.RunID, Home: ctr.Home, Name: name, Image: ctr.Image, Mirror: ctr.Mirror,
		Env: names, Mounts: mounts, Limits: ctr.Limits, Cmd: cmd, Attach: attach})
	if err != nil {
		return nil, err
	}
	env, err := container.HostEnv(os.Environ(), vars)
	if err != nil {
		return nil, err
	}
	run := exec.Command("docker", docker...)
	run.Env = env
	return run, nil
}

// PrepareSession readies the volume of a live session's container, c, for
// Interactive: Claude's sign-in is there, the other providers' sign-ins c
// holds are seeded, and Claude Code's settings skip its first-run screens.
func (c *Container) PrepareSession(ctx context.Context) error {
	if err := c.check(ctx); err != nil {
		return err
	}
	if err := c.checkClaudeAuth(ctx); err != nil {
		return err
	}
	if err := c.seedOthers(ctx, "claude"); err != nil {
		return err
	}
	args, err := container.SessionSeedArgs(c.step())
	if err != nil {
		return err
	}
	if err := (container.Docker{}).Run(ctx, args...); err != nil {
		return fmt.Errorf("readying the session's volume: %w", err)
	}
	return nil
}

// EndSession saves what a live session in c leaves, once its container is
// gone: the Codex sign-in it refreshed, as runs do, and the transcripts of
// every Claude Code session in its volume (a /clear goes on under a new
// session id), written to the host files main and subagents, which it
// makes.
func (c *Container) EndSession(main, subagents string) error {
	var errs []error
	if c.CodexAuth != "" {
		if err := c.saveCodex(); err != nil {
			errs = append(errs, fmt.Errorf("saving the sign-in codex refreshed: %w", err))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*(stepDeadline+removeTimeout))
	defer cancel()
	for file, sub := range map[string]bool{main: false, subagents: true} {
		args, err := container.TranscriptArgs(c.step(), sub)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(file), 0o755)
		}
		if err == nil {
			err = container.Docker{}.OutputFile(ctx, file, args...)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("copying the transcript to %s: %w", file, err))
		}
	}
	return errors.Join(errs...)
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
		return startIn(ctx, "claude", s, claudeCmd(s), claudeVars, claudeAuth(&ctr), ctr.checkClaudeAuth, parseLog)
	}
	return start(c.bin(), c.Args(s), s, append(os.Environ(), s.Env...), parseLog, "")
}

// claudeVars are set in a container run's container. Claude Code keeps its
// sessions in the run volume, so a later run's --resume finds them.
var claudeVars = []string{container.ClaudeConfigVar}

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
