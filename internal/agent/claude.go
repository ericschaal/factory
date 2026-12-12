package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	if s.Resume {
		args = append(args, "--resume", s.SessionID)
	} else if s.SessionID != "" {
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
		s.SessionID = newSessionID()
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

// Ask runs a one-shot prompt with no tools.
func (c *Claude) Ask(ctx context.Context, dir, model, prompt, schema string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args := []string{"-p", "--model", model, "--tools", ""}
	if schema != "" {
		args = append(args, "--output-format", "json", "--json-schema", schema)
	}
	cmd := sh.Command(ctx, c.bin(), append(args, "--", prompt)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		msg := ""
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			msg = string(ee.Stderr)
		}
		shErr := &sh.Error{Cmd: "claude -p (helper)", Err: err, Stderr: msg + string(out)}
		if ctx.Err() != nil {
			return "", fmt.Errorf("claude helper: %w: %w", ctx.Err(), shErr)
		}
		return "", shErr
	}
	s := strings.TrimSpace(string(out))
	if isLimit(s) && len(s) < 300 {
		return "", fmt.Errorf("claude helper: %s", s)
	}
	if schema == "" {
		return s, nil
	}
	var res resultLine
	if err := json.Unmarshal(out, &res); err != nil {
		return "", fmt.Errorf("claude helper: %w", err)
	}
	if res.IsError || len(res.Structured) == 0 || string(res.Structured) == "null" {
		return "", fmt.Errorf("claude helper: no structured output (%s): %s", res.Subtype, res.Result)
	}
	return string(res.Structured), nil
}

// Probe sends model a one-word prompt from an empty directory with no tools.
// A request the usage limit rejects costs nothing; one it accepts is a single
// short turn. It runs on the host, signed in as the confined runs are:
// s.Container is not used.
func (c *Claude) Probe(ctx context.Context, s Spec) (agentrun.Result, error) {
	model := s.Model
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "factory-probe-")
	if err != nil {
		return agentrun.Result{}, err
	}
	defer os.RemoveAll(dir)
	logPath := filepath.Join(dir, "probe.log")
	f, err := os.Create(logPath)
	if err != nil {
		return agentrun.Result{}, err
	}
	cmd := sh.Command(ctx, c.bin(), "-p", "--model", model, "--tools", "", "--strict-mcp-config",
		"--output-format", "stream-json", "--verbose", "--", "Reply with OK.")
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = f, f
	runErr := cmd.Run()
	f.Close()
	var r agentrun.Result
	parseLog(logPath, &r, time.Now())
	var limit *agentrun.LimitError
	if errors.As(r.Err, &limit) {
		return r, nil
	}
	if runErr != nil || r.IsError {
		if runErr == nil {
			runErr = errors.New(r.Text)
		}
		b, _ := os.ReadFile(logPath)
		return r, &sh.Error{Cmd: "claude -p (limit probe)", Err: runErr, Stderr: string(b)}
	}
	return r, nil
}

// newSessionID is a random UUID, the form Claude Code takes for a session id.
func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// resultLine is a stream-json line: the final result, the init line (Model),
// or a rate_limit_event.
type resultLine struct {
	Type       string          `json:"type"`
	Subtype    string          `json:"subtype"`
	IsError    bool            `json:"is_error"`
	Result     string          `json:"result"`
	SessionID  string          `json:"session_id"`
	Errors     []string        `json:"errors"`
	Structured json.RawMessage `json:"structured_output"`
	Model      string          `json:"model"`
	// Since is what the session used since its previous result, by model.
	// total_cost_usd is not used: it keeps counting across a resume, so it
	// holds the earlier runs of the session too.
	Since map[string]modelUsage `json:"model_usage_since_last_result"`
	// Message is an assistant line's message: its id and token usage.
	Message *struct {
		ID    string       `json:"id"`
		Usage messageUsage `json:"usage"`
	} `json:"message"`
	// APIErrorType is "rate_limit_error" when a usage or rate limit ended
	// the run; the result text is then only a human line whose wording moves.
	APIErrorType  string `json:"api_error_type"`
	RateLimitInfo *struct {
		Status   string `json:"status"`   // "rejected" when the limit was hit
		ResetsAt int64  `json:"resetsAt"` // unix seconds
	} `json:"rate_limit_info"`
}

type modelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
}

type messageUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

// addTokens adds a message's or a model's token counts to u.
func addTokens(u *agentrun.Usage, input, output, cacheRead, cacheWrite int64) {
	u.Input += input
	u.Output += output
	u.CacheRead += cacheRead
	u.CacheWrite += cacheWrite
}

// claudeLog is what parseLog has read of a stream-json log so far.
type claudeLog struct {
	last          *resultLine
	rejectedUntil int64 // reset time of the last rejected rate_limit_event
	// Non-JSON lines (stderr): the turn that ended in the last result's, and
	// those since, from the start of a resumed turn when one has started.
	before, plain []string
	// A resumed turn has started since the last result and not ended.
	open bool
	// The assistant messages since the last result, by id: a turn that was
	// stopped leaves only these.
	unreported map[string]messageUsage
}

// parseLog reads a run's stream-json log and fills in the result fields.
func parseLog(path string, r *agentrun.Result, now time.Time) {
	f, offset, err := openRunLog(path)
	if err != nil {
		failedLog(r, err)
		return
	}
	defer f.Close()
	l := claudeLog{unreported: map[string]messageUsage{}}
	flushMessages := func() {
		for _, m := range l.unreported {
			r.Usage.Unpriced = true
			addTokens(&r.Usage, m.InputTokens, m.OutputTokens, m.CacheReadInputTokens, m.CacheCreationInputTokens)
		}
		clear(l.unreported)
	}
	err = scanRunLog(f, offset, func(line []byte) { l.line(line, r) }, func() {
		flushMessages()
		r.SessionID = ""
		l.last, l.before, l.plain, l.open, l.rejectedUntil = nil, nil, nil, false, 0
	})
	flushMessages()
	// A resumed turn that is still open has no final result of its own.
	final := l.last
	if l.open {
		final = nil
	}
	resumeFailed := false
	r.Text, r.Structured, r.IsError = "", nil, false
	if final != nil {
		r.SessionID, r.Text, r.IsError = final.SessionID, final.Result, final.IsError
		if !final.IsError && len(final.Structured) > 0 && string(final.Structured) != "null" {
			r.Structured = final.Structured
		}
		resumeFailed = slices.ContainsFunc(final.Errors, noConversation)
	}
	var limit *agentrun.LimitError
	if final == nil || final.IsError {
		lines := l.plain
		if final != nil {
			lines = slices.Concat(l.before, l.plain, final.Errors, []string{final.Result})
		}
		resumeFailed = resumeFailed || slices.ContainsFunc(lines, noConversation)
		limit = l.limit(final, lines, now)
	}
	var errs []error
	if resumeFailed {
		errs = append(errs, agentrun.ErrSessionNotFound)
	}
	if limit != nil {
		limit.Model = r.Model
		errs = append(errs, limit)
	}
	r.Err = errors.Join(errs...)
	failedLog(r, err)
}

// line reads one line of the log: a stream-json event, or stderr.
func (l *claudeLog) line(ln []byte, r *agentrun.Result) {
	if len(ln) > 0 && ln[0] == '{' {
		var rl resultLine
		if json.Unmarshal(ln, &rl) == nil {
			l.event(&rl, r)
		}
		return
	}
	if s := strings.TrimSpace(string(ln)); s != "" {
		l.plain = append(l.plain, s)
		if len(l.plain) > 20 {
			l.plain = l.plain[1:]
		}
	}
}

func (l *claudeLog) event(rl *resultLine, r *agentrun.Result) {
	switch {
	case rl.Type == "result":
		l.result(rl, r)
	case rl.Type == "assistant" && rl.Message != nil:
		l.unreported[rl.Message.ID] = rl.Message.Usage
	case rl.Type == "system" && rl.Subtype == "init":
		l.init(rl, r)
	case rl.Type == "rate_limit_event" && rl.RateLimitInfo != nil && rl.RateLimitInfo.Status == "rejected":
		l.rejectedUntil = rl.RateLimitInfo.ResetsAt
	}
}

// result ends a turn, and adds what it used to r.
func (l *claudeLog) result(rl *resultLine, r *agentrun.Result) {
	l.last, l.open = rl, false
	l.before, l.plain = l.plain, nil
	for _, m := range rl.Since {
		r.Usage.CostUSD += m.CostUSD
		addTokens(&r.Usage, m.InputTokens, m.OutputTokens, m.CacheReadInputTokens, m.CacheCreationInputTokens)
	}
	clear(l.unreported)
}

// init starts a turn.
func (l *claudeLog) init(rl *resultLine, r *agentrun.Result) {
	// A resumed turn appends to the log: judge it on its own.
	l.rejectedUntil = 0
	// Its stderr starts here: what came after the last result
	// was the previous turn's.
	if l.last != nil {
		l.open, l.plain = true, nil
	}
	if rl.Model != "" {
		r.Model = rl.Model
	}
	// A turn stopped before its result leaves its session here.
	if rl.SessionID != "" {
		r.SessionID = rl.SessionID
	}
}

// limit is the usage or rate limit that ended the last turn, nil if none:
// final is its result, nil when it has none, and lines are its error lines.
func (l *claudeLog) limit(final *resultLine, lines []string, now time.Time) *agentrun.LimitError {
	var limit *agentrun.LimitError
	for _, c := range lines {
		if isLimit(c) {
			limit = &agentrun.LimitError{Line: c, Reset: limitReset(c, now)}
		}
	}
	// The typed fields are the contract; the wording above is a fallback
	// for stderr and older CLIs.
	if final == nil || final.APIErrorType != "rate_limit_error" {
		return limit
	}
	reset := time.Time{}
	if limit != nil {
		reset = limit.Reset
	}
	if l.rejectedUntil > 0 {
		reset = time.Unix(l.rejectedUntil, 0)
	} else if reset.IsZero() {
		reset = limitReset(final.Result, now)
	}
	return &agentrun.LimitError{Line: final.Result, Reset: reset}
}

// noConversation reports whether an error line of Claude Code says the
// session to resume does not exist.
func noConversation(s string) bool { return strings.Contains(s, "No conversation found") }

var limitRE = regexp.MustCompile(`(?i)(usage limit|rate limit|hit your (?:[\w-]+ )?limit|limit reached|limit will reset|out of extra usage)`)

// isLimit reports whether an error line of Claude Code is a usage or rate
// limit. The match is loose on purpose: the wording changes, and the raw
// line is logged.
func isLimit(s string) bool { return limitRE.MatchString(s) }

var (
	unixRE  = regexp.MustCompile(`\|(\d{10})\b`)
	clockRE = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?`)
)

// limitReset reads the reset time from a limit message of Claude Code, zero
// if none.
func limitReset(s string, now time.Time) time.Time {
	if m := unixRE.FindStringSubmatch(s); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return time.Unix(n, 0)
	}
	m := clockRE.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}
	}
	h, _ := strconv.Atoi(m[1])
	minute := 0
	if m[2] != "" {
		minute, _ = strconv.Atoi(m[2])
	}
	switch strings.ToLower(m[3]) {
	case "pm":
		if h < 12 {
			h += 12
		}
	case "am":
		if h == 12 {
			h = 0
		}
	}
	if h > 23 || minute > 59 {
		return time.Time{}
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), h, minute, 0, 0, now.Location())
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
	}
	return t
}
