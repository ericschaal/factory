package agent

import (
	"bufio"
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

// Args builds the command line for a spec.
func (c *Claude) Args(s Spec) []string {
	args := []string{"-p", "--model", s.Model, "--output-format", "stream-json", "--verbose"}
	if s.Resume {
		args = append(args, "--resume", s.SessionID)
	} else if s.SessionID != "" {
		args = append(args, "--session-id", s.SessionID)
	}
	if s.PluginDir != "" {
		args = append(args, "--plugin-dir", s.PluginDir)
	}
	if sandboxed(s) {
		// Hooks and MCP servers run outside the sandbox, so the run loads none
		// from its folder, where it could have written them. --add-dir would
		// make s.AddDirs writable in the sandbox: the settings let it read them.
		args = append(args, "--setting-sources", "user", "--strict-mcp-config", "--settings", claudeSandbox(s))
		// The settings hold the file tools to the run's folders.
		s.AllowedTools = slices.DeleteFunc(slices.Clone(s.AllowedTools), func(t string) bool { return isFileEdit(t) || isFileRead(t) })
		s.SystemPrompt = strings.TrimSpace(s.SystemPrompt + "\n\n" + SandboxNote)
	} else {
		for _, d := range s.AddDirs {
			args = append(args, "--add-dir", d)
		}
	}
	if s.JSONSchema != "" {
		args = append(args, "--json-schema", s.JSONSchema)
	}
	if s.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(s.MaxTurns))
	}
	// Nobody can answer a prompt, so a confined run refuses instead of asking.
	return append(toolArgs(args, s, "--permission-mode", "dontAsk"), "--", prompt(s))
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
// the terminal, starting with s's skill and prompt. Only the plugin, model and tools of s
// apply.
func (c *Claude) InteractiveArgs(s Spec) []string {
	args := []string{"--model", s.Model}
	if s.PluginDir != "" {
		args = append(args, "--plugin-dir", s.PluginDir)
	}
	// dontAsk would refuse the AskUserQuestion dialog too, whatever allows it.
	// The default mode keeps the dialog, and refuseAsks turns down every
	// other prompt, so a confined session still refuses rather than asks.
	return append(toolArgs(args, s, "--permission-mode", "default", "--settings", refuseAsks), "--", prompt(s))
}

// Interactive is Claude Code started with InteractiveArgs.
func (c *Claude) Interactive(s Spec) (*exec.Cmd, error) {
	bin, err := exec.LookPath(c.bin())
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, c.InteractiveArgs(s)...)
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(), s.Env...)
	return cmd, nil
}

// refuseAsks is Claude Code settings with a PermissionRequest hook that
// refuses every permission prompt except the AskUserQuestion dialog.
var refuseAsks = func() string {
	refusal, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PermissionRequest",
		"decision": map[string]string{"behavior": "deny",
			"message": "Refused: this session only reads and files beads, and this is not on its allow list. Work it cannot do belongs in a bead."},
	}})
	if err != nil || strings.Contains(string(refusal), "'") {
		panic("refuseAsks: the refusal must be JSON with no single quote")
	}
	settings, err := json.Marshal(map[string]any{"hooks": map[string]any{"PermissionRequest": []any{map[string]any{
		"matcher": "^(?!AskUserQuestion$).*",
		"hooks":   []any{map[string]string{"type": "command", "command": "echo '" + string(refusal) + "'"}},
	}}}})
	if err != nil {
		panic(err)
	}
	return string(settings)
}()

// toolArgs appends the flags that say what tools s may use, with confined
// (the permission mode and its settings) when s is confined. The prompt goes
// after them and after "--": --allowedTools otherwise swallows it.
func toolArgs(args []string, s Spec, confined ...string) []string {
	if s.Confined {
		args = append(append(args, "--tools", strings.Join(s.Tools, ",")), confined...)
		args = append(args, "--strict-mcp-config")
	}
	if s.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", s.SystemPrompt)
	}
	if len(s.DisallowedTools) > 0 {
		args = append(args, "--disallowedTools", strings.Join(s.DisallowedTools, ","))
	}
	if len(s.AllowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(s.AllowedTools, ","))
	}
	return args
}

// Start launches the run and writes its pid file. A new run gets a session
// id chosen here unless s names one, so the result has it even when the run
// dies before its log does. A run with a Container starts in it.
func (c *Claude) Start(ctx context.Context, s Spec) (Run, error) {
	if !s.Resume && s.SessionID == "" {
		s.SessionID = newSessionID()
	}
	if contained(s) {
		s.SystemPrompt = strings.TrimSpace(s.SystemPrompt + "\n\n" + ContainerNote)
		return startIn(ctx, s, claudeCmd(s), claudeVars, nil, nil, parseLog)
	}
	return start(c.bin(), c.Args(s), s, runEnv(s, claudeLogin), parseLog, sandboxBlocks(s, claudeBlocks), "")
}

// claudeVars are set in a container run's container. Claude Code keeps its
// sessions in the run volume, so a later run's --resume finds them.
var claudeVars = []string{"CLAUDE_CONFIG_DIR=" + container.WorkDir + "/.claude-config"}

// claudeCmd is the command a container run starts: claude -p with the
// image's plugin and every permission, since the container is the boundary.
// Its credentials come from the container's env file only.
func claudeCmd(s Spec) []string {
	args := []string{"claude", "-p", "--model", s.Model, "--output-format", "stream-json", "--verbose"}
	if s.Resume {
		args = append(args, "--resume", s.SessionID)
	} else if s.SessionID != "" {
		args = append(args, "--session-id", s.SessionID)
	}
	args = append(args, "--plugin-dir", container.PluginDir)
	if s.JSONSchema != "" {
		args = append(args, "--json-schema", s.JSONSchema)
	}
	if s.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(s.MaxTurns))
	}
	args = append(args, "--permission-mode", "bypassPermissions")
	if s.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", s.SystemPrompt)
	}
	return append(args, "--", prompt(s))
}

// ContainerArgs is the docker command line of a run in the container name.
func (c *Claude) ContainerArgs(s Spec, name string) ([]string, error) {
	return dockerArgs(s, name, claudeCmd(s), claudeVars, nil)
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
		if ee, ok := err.(*exec.ExitError); ok {
			msg = string(ee.Stderr)
		}
		return "", &sh.Error{Cmd: "claude -p (helper)", Err: err, Stderr: msg + string(out)}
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
// short turn.
func (c *Claude) Probe(ctx context.Context, model string) (agentrun.Result, error) {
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

// parseLog reads a run's stream-json log and fills in the result fields.
func parseLog(path string, r *agentrun.Result, now time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	var last *resultLine
	var rejectedUntil int64 // reset time of the last rejected rate_limit_event
	// Non-JSON lines (stderr): the turn that ended in the last result's, and
	// those since, from the start of a resumed turn when one has started.
	var before, plain []string
	// A resumed turn has started since the last result and not ended.
	open := false
	// The assistant messages since the last result, by id: a turn that was
	// stopped leaves only these.
	unreported := map[string]messageUsage{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		ln := sc.Bytes()
		if len(ln) > 0 && ln[0] == '{' {
			var rl resultLine
			if json.Unmarshal(ln, &rl) == nil {
				switch {
				case rl.Type == "result":
					last, open = &rl, false
					before, plain = plain, nil
					for _, m := range rl.Since {
						r.Usage.CostUSD += m.CostUSD
						r.Usage.Input += m.InputTokens
						r.Usage.Output += m.OutputTokens
						r.Usage.CacheRead += m.CacheReadInputTokens
						r.Usage.CacheWrite += m.CacheCreationInputTokens
					}
					clear(unreported)
				case rl.Type == "assistant" && rl.Message != nil:
					unreported[rl.Message.ID] = rl.Message.Usage
				case rl.Type == "system" && rl.Subtype == "init":
					// A resumed turn appends to the log: judge it on its own.
					rejectedUntil = 0
					// Its stderr starts here: what came after the last result
					// was the previous turn's.
					if last != nil {
						open, plain = true, nil
					}
					if rl.Model != "" {
						r.Model = rl.Model
					}
					// A turn stopped before its result leaves its session here.
					if rl.SessionID != "" {
						r.SessionID = rl.SessionID
					}
				case rl.Type == "rate_limit_event" && rl.RateLimitInfo != nil && rl.RateLimitInfo.Status == "rejected":
					rejectedUntil = rl.RateLimitInfo.ResetsAt
				}
			}
			continue
		}
		if s := strings.TrimSpace(string(ln)); s != "" {
			plain = append(plain, s)
			if len(plain) > 20 {
				plain = plain[1:]
			}
		}
	}
	for _, m := range unreported {
		r.Usage.Unpriced = true
		r.Usage.Input += m.InputTokens
		r.Usage.Output += m.OutputTokens
		r.Usage.CacheRead += m.CacheReadInputTokens
		r.Usage.CacheWrite += m.CacheCreationInputTokens
	}
	resumeFailed := false
	if last != nil {
		r.SessionID, r.Text, r.IsError = last.SessionID, last.Result, last.IsError
		// A resumed run appends to the same log: only the last result counts.
		r.Structured = nil
		if len(last.Structured) > 0 && string(last.Structured) != "null" {
			r.Structured = last.Structured
		}
		for _, e := range last.Errors {
			if strings.Contains(e, "No conversation found") {
				resumeFailed = true
			}
		}
	}
	// The run is judged on its last turn: one still open after the last
	// result, or the one that ended in it. A turn that succeeded is never a
	// limit, whatever a hook or a tool printed.
	final := last
	if open {
		final = nil
	}
	var limit *agentrun.LimitError
	if final == nil || final.IsError {
		candidates := plain
		if final != nil {
			candidates = slices.Concat(before, plain, final.Errors, []string{final.Result})
		}
		for _, c := range candidates {
			if strings.Contains(c, "No conversation found") {
				resumeFailed = true
			}
			if isLimit(c) {
				limit = &agentrun.LimitError{Line: c, Reset: limitReset(c, now)}
			}
		}
		// The typed fields are the contract; the wording above is a fallback
		// for stderr and older CLIs.
		if final != nil && final.APIErrorType == "rate_limit_error" {
			reset := time.Time{}
			if limit != nil {
				reset = limit.Reset
			}
			if rejectedUntil > 0 {
				reset = time.Unix(rejectedUntil, 0)
			} else if reset.IsZero() {
				reset = limitReset(final.Result, now)
			}
			limit = &agentrun.LimitError{Line: final.Result, Reset: reset}
		}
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
}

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
	min := 0
	if m[2] != "" {
		min, _ = strconv.Atoi(m[2])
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
	if h > 23 || min > 59 {
		return time.Time{}
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), h, min, 0, 0, now.Location())
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
	}
	return t
}
