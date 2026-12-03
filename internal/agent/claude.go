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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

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
	for _, d := range s.AddDirs {
		args = append(args, "--add-dir", d)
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
// dies before its log does.
func (c *Claude) Start(ctx context.Context, s Spec) (Run, error) {
	if !s.Resume && s.SessionID == "" {
		s.SessionID = newSessionID()
	}
	return start(c.bin(), c.Args(s), s, nil, ParseLog)
}

// start launches bin, in its own process group so Kill stops everything it
// started, with its output in s.LogPath, and writes its pid file. parse reads
// the log when the run exits.
func start(bin string, args []string, s Spec, env []string, parse func(path string, r *Result, now time.Time)) (*proc, error) {
	if err := os.MkdirAll(filepath.Dir(s.LogPath), 0o755); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	// Kill stops the run, not a context: this one is never done.
	cmd := sh.Command(context.Background(), bin, args...)
	cmd.Dir = s.Dir
	cmd.Env = append(append(os.Environ(), s.Env...), env...)
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	if s.PIDPath != "" {
		writePID(s.PIDPath, cmd.Process.Pid, bin)
	}
	r := &proc{cmd: cmd, pgid: cmd.Process.Pid, log: logf, spec: s, parse: parse, done: make(chan struct{})}
	go r.wait()
	return r, nil
}

type proc struct {
	cmd    *exec.Cmd
	pgid   int // the run's process group: its leader is cmd
	log    *os.File
	spec   Spec
	parse  func(path string, r *Result, now time.Time)
	done   chan struct{}
	res    Result
	mu     sync.Mutex
	killed bool
	reaped bool // cmd.Wait has returned
	// leftovers: the group still had members when cmd.Wait returned. An
	// empty group's id is free for reuse.
	leftovers bool
}

func (p *proc) wait() {
	err := p.cmd.Wait()
	p.mu.Lock()
	p.reaped = true
	p.leftovers = syscall.Kill(-p.pgid, 0) == nil
	p.mu.Unlock()
	p.log.Close()
	if p.spec.PIDPath != "" {
		_ = os.Remove(p.spec.PIDPath)
	}
	res := Result{}
	if err != nil {
		res.ExitCode = -1
		if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		}
	}
	p.parse(p.spec.LogPath, &res, time.Now())
	if res.SessionID == "" {
		res.SessionID = p.spec.SessionID
	}
	p.mu.Lock()
	res.Killed = p.killed
	p.mu.Unlock()
	p.res = res
	close(p.done)
}

func (p *proc) Wait() Result { <-p.done; return p.res }
func (p *proc) PID() int     { return p.cmd.Process.Pid }

// Kill stops the run's process group: SIGTERM to all of it, then SIGKILL to
// whatever is left once the main process has exited, or 10 seconds on. A run
// whose main process wait has already reaped is not marked killed; what was
// left of its group then gets SIGKILL at once. POSIX does not reuse a group's
// id while it has members, so that signal goes only to a group that still
// had members at the reap; one that has emptied since is a rare reuse risk
// this accepts.
func (p *proc) Kill() {
	p.mu.Lock()
	reaped, leftovers := p.reaped, p.leftovers
	if !reaped {
		// Under p.mu, so wait marks the run killed only if it was signalled
		// before the reap.
		p.killed = true
		_ = syscall.Kill(-p.pgid, syscall.SIGTERM)
	}
	p.mu.Unlock()
	if reaped {
		if leftovers {
			_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
		}
		return
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
	}
	// wait has reaped the main process, or is about to: the group's id is
	// still the run's while members remain.
	_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
	<-p.done
}

// Parse reads a run's stream-json log.
func (c *Claude) Parse(logPath string, now time.Time) Result {
	var r Result
	ParseLog(logPath, &r, now)
	return r
}

// Ask runs a one-shot prompt with no tools.
func (c *Claude) Ask(ctx context.Context, dir, model, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := sh.Command(ctx, c.bin(), "-p", "--model", model, "--tools", "", "--", prompt)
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
	if IsLimit(s) && len(s) < 300 {
		return "", fmt.Errorf("claude helper: %s", s)
	}
	return s, nil
}

// Probe sends model a one-word prompt from an empty directory with no tools.
// A request the usage limit rejects costs nothing; one it accepts is a single
// short turn.
func (c *Claude) Probe(ctx context.Context, model string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "factory-probe-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	logPath := filepath.Join(dir, "probe.log")
	f, err := os.Create(logPath)
	if err != nil {
		return Result{}, err
	}
	cmd := sh.Command(ctx, c.bin(), "-p", "--model", model, "--tools", "", "--strict-mcp-config",
		"--output-format", "stream-json", "--verbose", "--", "Reply with OK.")
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = f, f
	runErr := cmd.Run()
	f.Close()
	var r Result
	ParseLog(logPath, &r, time.Now())
	if r.Limit {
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
