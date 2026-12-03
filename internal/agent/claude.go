package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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

// Start launches the run in its own process group, so Kill stops everything it
// started, and writes its pid file. A new run gets a session id chosen here
// unless s names one, so the result has it even when the run dies before
// its log does.
func (c *Claude) Start(ctx context.Context, s Spec) (Run, error) {
	if !s.Resume && s.SessionID == "" {
		s.SessionID = newSessionID()
	}
	if err := os.MkdirAll(filepath.Dir(s.LogPath), 0o755); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(c.bin(), c.Args(s)...)
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(), s.Env...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	if s.PIDPath != "" {
		_ = os.WriteFile(s.PIDPath, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
	}
	r := &proc{cmd: cmd, log: logf, spec: s, done: make(chan struct{})}
	go r.wait()
	return r, nil
}

type proc struct {
	cmd    *exec.Cmd
	log    *os.File
	spec   Spec
	done   chan struct{}
	res    Result
	mu     sync.Mutex
	killed bool
}

func (p *proc) wait() {
	err := p.cmd.Wait()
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
	ParseLog(p.spec.LogPath, &res, time.Now())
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

func (p *proc) Kill() {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	pid := p.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		// Still ours: Wait has not reaped it, so the pid cannot be reused yet.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-p.done
	}
}

// KillStale stops a run left behind by an earlier dispatcher, from its pid
// file. It reports whether a process was found.
func KillStale(pidPath string) bool {
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return false
	}
	// After a reboot the pid may belong to something else: only signal it if
	// it is still that run, a claude process that started when the pid file
	// was written.
	st, err := os.Stat(pidPath)
	if err != nil {
		return false
	}
	written := st.ModTime()
	if !isRun(pid, written) {
		return false
	}
	_ = os.Remove(pidPath)
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	for i := 0; i < 20 && isRun(pid, written); i++ {
		time.Sleep(500 * time.Millisecond)
	}
	if isRun(pid, written) {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	return true
}

// isRun reports whether pid is a live claude process that started within a
// minute before its pid file was written.
func isRun(pid int, written time.Time) bool {
	out, err := exec.Command("ps", "-o", "lstart=,command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	line := strings.TrimSpace(string(out))
	if len(line) < 24 || !strings.Contains(line[24:], "claude") {
		return false
	}
	started, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(line[:24]), " "), time.Local)
	if err != nil {
		return false
	}
	d := written.Sub(started)
	return d > -5*time.Second && d < time.Minute
}

// Ask runs a one-shot prompt with no tools.
func (c *Claude) Ask(ctx context.Context, dir, model, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin(), "-p", "--model", model, "--tools", "", "--", prompt)
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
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

// newSessionID is a random UUID, the form Claude Code takes for a session id.
func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
