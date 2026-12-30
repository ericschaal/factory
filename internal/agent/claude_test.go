package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/sh"
)

func TestParseLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	writeFile(t, p, `No conversation found with session ID: abc
{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"abc","errors":["No conversation found with session ID: abc"]}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if !errors.Is(r.Err, agentrun.ErrSessionNotFound) || !r.IsError || (limitOf(r) != nil) {
		t.Fatalf("%+v", r)
	}
	writeFile(t, p, `{"type":"assistant"}
{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1796200000","session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil || resetOf(r).Unix() != 1796200000 {
		t.Fatalf("%+v", r)
	}
	// A limit word in the agent's normal final message is not a limit.
	writeFile(t, p, `{"type":"result","is_error":false,"result":"Added retry for the rate limit response","session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) != nil {
		t.Fatalf("false limit: %+v", r)
	}
}

// The CLI's 5-hour limit, as it ended factory-eiz's review on 2026-12-02:
// the wording matched no pattern, so the run read as "no result".
func TestParseLogUsageLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	writeFile(t, p, `{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400,"rateLimitType":"five_hour"},"session_id":"s"}
{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)"}]},"error":"rate_limit","session_id":"s"}
{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error_type":"rate_limit_error","api_error":"usage_limit_reached","result":"You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)","session_id":"s"}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil || resetOf(r).Unix() != 1796225400 {
		t.Fatalf("%+v", r)
	}
	// Typed error with a wording no pattern knows, and no event: still a limit.
	writeFile(t, p, `{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"agentrun.Quota spent","session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil {
		t.Fatalf("%+v", r)
	}
	// A limit hit earlier, then a resumed turn that succeeds: not a limit.
	writeFile(t, p, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400},"session_id":"s"}
{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"agentrun.Quota spent","session_id":"s"}
{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if (limitOf(r) != nil) || r.Structured == nil {
		t.Fatalf("%+v", r)
	}
}

func TestClaudeLimitBeforeResult(t *testing.T) {
	t.Parallel()
	const rejected = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400}}` + "\n"
	const allowed = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796225400}}` + "\n"
	reset := time.Unix(1796225400, 0)
	for _, tt := range []struct {
		name, stream string
		limited      bool
		reset        time.Time
	}{
		{"interrupted", rejected, true, reset},
		{"rejected without a reset", `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}`, true, time.Time{}},
		{"generic final error", rejected + `{"type":"result","is_error":true,"result":"unavailable"}`, true, reset},
		{"allowed", allowed, false, time.Time{}},
		{"recovered", rejected + allowed, false, time.Time{}},
		{"resumed", rejected + `{"type":"system","subtype":"init"}`, false, time.Time{}},
		{"completed", rejected + `{"type":"result","is_error":false,"result":"done"}`, false, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var r agentrun.Result
			parseClaudeLogFrom(strings.NewReader(tt.stream), 0, &r, time.Now())
			limit := limitOf(r)
			if (limit != nil) != tt.limited {
				t.Fatalf("limit = %v, want limited %t", limit, tt.limited)
			}
			if limit != nil && (limit.Line == "" || !limit.Reset.Equal(tt.reset)) {
				t.Errorf("limit = %v, want a reason and reset %v", limit, tt.reset)
			}
		})
	}
}

// The run is judged on its last turn: stderr cannot turn a turn that
// succeeded into a limit, nor an earlier turn's limit outlive a resume.
func TestParseLogLastTurn(t *testing.T) {
	const done = `{"outcome":"done"}`
	for _, c := range []struct {
		log            string
		wantLimit      bool
		wantStructured string
	}{
		{"success-stderr-limit.jsonl", false, done},
		{"success-trailing-stderr.jsonl", false, done},
		{"resumed-success.jsonl", false, done},
		{"resumed-after-trailing-stderr-failed.jsonl", false, ""},
		{"resumed-after-trailing-stderr-open.jsonl", false, ""},
		{"resumed-open-limit.jsonl", true, ""},
		{"failed-stderr-limit.jsonl", true, ""},
	} {
		t.Run(strings.TrimSuffix(c.log, ".jsonl"), func(t *testing.T) {
			var r agentrun.Result
			parseLog(filepath.Join("testdata", "claude", c.log), &r, time.Now())
			if (limitOf(r) != nil) != c.wantLimit {
				t.Fatalf("limit %v (%q), want %v", (limitOf(r) != nil), lineOf(r), c.wantLimit)
			}
			if c.wantLimit && resetOf(r).Unix() != 1796200000 {
				t.Errorf("reset %v, want 1796200000", resetOf(r))
			}
			if string(r.Structured) != c.wantStructured {
				t.Errorf("structured %s, want %s", r.Structured, c.wantStructured)
			}
		})
	}
}

// A run killed before its first result still names its session, so the
// next run can resume it.
func TestParseLogStoppedBeforeResult(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	writeFile(t, p, `{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s-1"}
{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"output_tokens":5}},"session_id":"s-1"}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if r.SessionID != "s-1" || r.Structured != nil || r.Usage.Input != 10 {
		t.Fatalf("%+v", r)
	}
}

func TestParseLogStructured(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	// A run, then a repair turn resumed into the same log: the last result wins.
	writeFile(t, p, `{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","result":"I could not","session_id":"s"}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if r.Structured != nil || r.Model != "claude-opus-x" {
		t.Fatalf("%+v", r)
	}
	writeFile(t, p, `{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if string(r.Structured) != `{"verdict":"merge"}` {
		t.Fatalf("%s", r.Structured)
	}
}

func TestParseLogUsage(t *testing.T) {
	const (
		// A result reports the session's whole cost in total_cost_usd, and
		// what this turn used in model_usage_since_last_result.
		turn1 = `{"type":"result","total_cost_usd":5,"model_usage_since_last_result":{"m":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":30,"cacheCreationInputTokens":4,"costUSD":0.5}}}`
		turn2 = `{"type":"result","total_cost_usd":5.25,"model_usage_since_last_result":{"m":{"inputTokens":1,"outputTokens":1,"cacheReadInputTokens":10,"cacheCreationInputTokens":2,"costUSD":0.25}}}`
		// A result with nothing used since the last one, as after a background
		// task's notice.
		empty = `{"type":"result","total_cost_usd":5.25,"model_usage_since_last_result":null}`
		// A message streamed in parts repeats its id.
		msgA1 = `{"type":"assistant","message":{"id":"a","usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":100,"cache_creation_input_tokens":10}}}`
		msgA2 = `{"type":"assistant","message":{"id":"a","usage":{"input_tokens":1,"output_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":10}}}`
		msgB  = `{"type":"assistant","message":{"id":"b","usage":{"input_tokens":2,"output_tokens":5,"cache_read_input_tokens":200,"cache_creation_input_tokens":20}}}`
	)
	for _, tt := range []struct {
		name  string
		lines []string
		want  agentrun.Usage
	}{
		{"one turn", []string{msgA1, turn1}, agentrun.Usage{CostUSD: 0.5, Input: 1, Output: 2, CacheRead: 30, CacheWrite: 4}},
		{"no model breakdown", []string{msgA1, msgA2, empty}, agentrun.Usage{Input: 1, Output: 3, CacheRead: 100, CacheWrite: 10, Unpriced: true}},
		{"repair turn adds its own use", []string{turn1, empty, turn2}, agentrun.Usage{CostUSD: 0.75, Input: 2, Output: 3, CacheRead: 40, CacheWrite: 6}},
		{"stopped before any result", []string{msgA1, msgA2, msgB}, agentrun.Usage{Input: 3, Output: 8, CacheRead: 300, CacheWrite: 30, Unpriced: true}},
		{"stopped after a result", []string{msgA1, turn1, msgB}, agentrun.Usage{CostUSD: 0.5, Input: 3, Output: 7, CacheRead: 230, CacheWrite: 24, Unpriced: true}},
		{"no turns", nil, agentrun.Usage{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "run.log")
			if err := os.WriteFile(p, []byte(strings.Join(tt.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var r agentrun.Result
			parseLog(p, &r, time.Now())
			if r.Usage != tt.want {
				t.Errorf("usage %+v, want %+v", r.Usage, tt.want)
			}
		})
	}
}

func TestClaudeUsageByModel(t *testing.T) {
	const log = `{"type":"assistant","message":{"id":"a","model":"author","usage":{"input_tokens":100}}}
{"type":"result","model_usage_since_last_result":{"author":{"inputTokens":3,"costUSD":1},"helper":{"inputTokens":4,"costUSD":2}}}
{"type":"assistant","message":{"id":"b","model":"helper","usage":{"output_tokens":5}}}`
	var r agentrun.Result
	parseClaudeLogFrom(strings.NewReader(log), 0, &r, time.Now())
	if r.Usage.Tokens() != 12 || r.ByModel["author"].CostUSD != 1 || r.ByModel["author"].Unpriced ||
		r.ByModel["helper"].Tokens() != 9 || !r.ByModel["helper"].Unpriced {
		t.Fatal(r.ByModel)
	}
}

func TestLimitReset(t *testing.T) {
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.Local)
	const message = "API Error: 400 You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC."
	if got := limitReset(message, now); !isLimit(message) || !got.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("API usage reset = %v, want the UTC date supplied by Claude", got)
	}
	if got := limitReset(strings.Replace(message, "UTC", "PST", 1), now); !got.IsZero() {
		t.Errorf("guessed a UTC date for a different time zone: %v", got)
	}
	if got := limitReset("You've hit your limit · resets 5pm", now); got.Hour() != 17 || got.Day() != 1 {
		t.Errorf("5pm: %v", got)
	}
	if got := limitReset("limit resets at 9:30am", now); got.Hour() != 9 || got.Minute() != 30 || got.Day() != 2 {
		t.Errorf("9:30am tomorrow: %v", got)
	}
	if !isLimit("You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)") {
		t.Error("5-hour limit wording")
	}
	if !limitReset("usage limit reached", now).IsZero() {
		t.Error("no time given")
	}
}

func TestArgsPutPromptLast(t *testing.T) {
	a := (&Claude{}).Args(Spec{Model: "sonnet", Skill: "implement-bead", Prompt: "x", SessionID: "s", Resume: true, AllowedTools: []string{"Read", "Bash"}})
	if a[len(a)-2] != "--" || a[len(a)-1] != "/factory:implement-bead x" {
		t.Fatalf("%v", a)
	}
}

// The command line of each run the factory starts on the host, as it was
// when the dispatcher wrote the slash command into the prompt itself.
func TestArgs(t *testing.T) {
	for _, c := range []struct {
		name string
		spec Spec
		want []string
	}{
		{"confined, resumed", Spec{Model: "claude-opus-5-5", Skill: "review-pr", Prompt: "x", SessionID: "s-2", PluginDir: "/p",
			Confined: true, Tools: []string{"Read"}, AllowedTools: []string{"Read"}},
			[]string{"-p", "--model", "claude-opus-5-5", "--output-format", "stream-json", "--verbose", "--session-id", "s-2", "--plugin-dir", "/p",
				"--tools", "Read", "--permission-mode", "dontAsk", "--strict-mcp-config", "--allowedTools", "Read", "--", "/factory:review-pr x"}},
		{"eval", Spec{Model: "claude-opus-5-5", Skill: "review-pr", Prompt: "/e/brief.md", MaxTurns: 20, Confined: true, Tools: []string{"Read"}, SystemPrompt: "sys"},
			[]string{"-p", "--model", "claude-opus-5-5", "--output-format", "stream-json", "--verbose", "--max-turns", "20",
				"--tools", "Read", "--permission-mode", "dontAsk", "--strict-mcp-config", "--append-system-prompt", "sys", "--", "/factory:review-pr /e/brief.md"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := (&Claude{}).Args(c.spec); !slices.Equal(got, c.want) {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestArgsEffort(t *testing.T) {
	if a := (&Claude{}).Args(Spec{Model: "m", Prompt: "p"}); slices.Contains(a, "--effort") {
		t.Errorf("no effort asked, but got %q", a)
	}
	a := (&Claude{}).Args(Spec{Model: "m", Prompt: "p", Effort: "high"})
	if i := slices.Index(a, "--effort"); i < 0 || a[i+1] != "high" {
		t.Errorf("want --effort high, got %q", a)
	}
	a, err := (&Claude{}).InteractiveArgs(Spec{Dir: "/repo", Model: "m", Effort: "max", Sandbox: &Sandbox{}})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(a, "--effort"); i < 0 || a[i+1] != "max" {
		t.Errorf("interactive: want --effort max, got %q", a)
	}
}

func TestArgsMaxTurns(t *testing.T) {
	if a := (&Claude{}).Args(Spec{Model: "m", Prompt: "p"}); slices.Contains(a, "--max-turns") {
		t.Errorf("no limit asked, but got %q", a)
	}
	a := (&Claude{}).Args(Spec{Model: "m", Prompt: "p", MaxTurns: 20})
	if i := slices.Index(a, "--max-turns"); i < 0 || a[i+1] != "20" {
		t.Errorf("want --max-turns 20, got %q", a)
	}
}

// The planner's session: restricted, in auto mode, with its tools, door
// and sandbox, and the bare slash command when the skill has no arguments.
func TestInteractiveArgs(t *testing.T) {
	got, err := (&Claude{}).InteractiveArgs(Spec{Dir: "/repo", Model: "opus", PluginDir: "/p", Skill: "plan-beads",
		Tools: []string{"Read", "Bash"}, AllowedTools: []string{"mcp__door__x"}, SystemPrompt: "hi",
		Sandbox: &Sandbox{Read: []string{"~/.gitconfig"}}, MCP: map[string][]string{"door": {"/bin/factory", "mcp", "--repo", "/repo"}}})
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := sandboxSettings("/repo", &Sandbox{Read: []string{"~/.gitconfig"}})
	want := []string{"--model", "opus", "--restricted", "--strict-mcp-config", "--permission-mode", "auto", "--tools", "Read,Bash",
		"--plugin-dir", "/p", "--settings", settings,
		"--mcp-config", `{"mcpServers":{"door":{"args":["mcp","--repo","/repo"],"command":"/bin/factory","type":"stdio"}}}`,
		"--append-system-prompt", "hi", "--allowedTools", "mcp__door__x", "--", "/factory:plan-beads"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if _, err := (&Claude{}).InteractiveArgs(Spec{MCP: map[string][]string{"door": nil}}); err == nil {
		t.Error("an MCP server with no command was accepted")
	}
}

// A session with subagents runs as an agent whose tools name them, so
// Claude Code starts no other; each has only its own tools, never the MCP
// servers'.
func TestInteractiveArgsSubagents(t *testing.T) {
	s := Spec{Model: "opus", Tools: []string{"Read", "Bash"}, MCP: map[string][]string{"door": {"/bin/door"}},
		Subagents: map[string]Subagent{"b": {"B", "be b", []string{"Read"}}, "a": {"A", "be a", []string{"Grep"}}}}
	got, err := (&Claude{}).InteractiveArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(got, "--tools"); i < 0 || got[i+1] != "Read,Bash,Agent" {
		t.Errorf("tools in %q, want Read,Bash,Agent", got)
	}
	if i := slices.Index(got, "--agent"); i < 0 || got[i+1] != sessionAgent {
		t.Errorf("args %q do not run as %s", got, sessionAgent)
	}
	i := slices.Index(got, "--agents")
	if i < 0 {
		t.Fatalf("no --agents in %q", got)
	}
	want := `{"a":{"description":"A","prompt":"be a","tools":["Grep"]},"b":{"description":"B","prompt":"be b","tools":["Read"]},` +
		`"factory-session":{"description":"The session the lead started.","prompt":"","tools":["Read","Bash","mcp__door","Agent(a, b)"]}}`
	if got[i+1] != want {
		t.Errorf("agents\n%s\nwant\n%s", got[i+1], want)
	}
	if s.Tools[len(s.Tools)-1] != "Bash" {
		t.Errorf("the spec's tools were changed to %q", s.Tools)
	}

	for name, sub := range map[string]map[string]Subagent{
		"no tools":         {"a": {"A", "", nil}},
		"the session name": {sessionAgent: {"A", "", []string{"Read"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := (&Claude{}).InteractiveArgs(Spec{Subagents: sub}); err == nil {
				t.Error("accepted")
			}
		})
	}
}

// The sandbox: on or not at all, never asking to run a command outside it;
// reads only the repo and what Read adds of the home directory; no writes
// in the repo.
func TestSandboxSettings(t *testing.T) {
	raw, err := sandboxSettings("/repo", &Sandbox{Read: []string{"~/.gitconfig"}})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Sandbox struct {
			Enabled, FailIfUnavailable, AllowUnsandboxedCommands, AutoAllowBashIfSandboxed bool
			Filesystem                                                                     struct{ DenyRead, AllowRead, DenyWrite []string }
			Network                                                                        map[string]any
		}
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	sb := got.Sandbox
	if !sb.Enabled || !sb.FailIfUnavailable || sb.AllowUnsandboxedCommands || !sb.AutoAllowBashIfSandboxed {
		t.Errorf("sandbox switches: %+v", sb)
	}
	fs := sb.Filesystem
	if !slices.Equal(fs.DenyRead, []string{"~/"}) || !slices.Equal(fs.AllowRead, []string{"/repo", "~/.gitconfig"}) ||
		!slices.Equal(fs.DenyWrite, []string{"/repo"}) {
		t.Errorf("filesystem: %+v", fs)
	}
	if sb.Network != nil {
		t.Errorf("the sandbox allows network: %v", sb.Network)
	}
}

// A run that dies before its log names a session still reports one: the
// one it was started in, chosen by the adapter for a new run.
func TestStartReportsSession(t *testing.T) {
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary")
	}
	c := &Claude{Bin: bin}
	start := func(s Spec) agentrun.Result {
		t.Helper()
		s.LogPath = filepath.Join(t.TempDir(), "run.log")
		r, err := c.Start(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		return r.Wait()
	}
	a, b := start(Spec{Model: "m", Prompt: "p", Confined: true}), start(Spec{Model: "m", Prompt: "p", Confined: true})
	if len(a.SessionID) != 36 || a.SessionID == b.SessionID {
		t.Errorf("new sessions %q and %q", a.SessionID, b.SessionID)
	}
	if got := start(Spec{Model: "m", Prompt: "p", Confined: true, SessionID: "s-1", Resume: true}).SessionID; got != "s-1" {
		t.Errorf("resumed session %q, want s-1", got)
	}
}

// Ask with a schema returns the structured output, and fails without one.
func TestClaudeAskSchema(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	script := `#!/bin/sh
echo "$@" > '` + filepath.Join(dir, "args") + `'
if [ -n "$FAKE_EMPTY" ]; then echo '{"type":"result","subtype":"error_max_structured_output_retries","is_error":true,"result":""}'; exit 0; fi
echo '{"type":"result","subtype":"success","result":"{\"n\":4}","structured_output":{"n":4}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Claude{Bin: bin}
	q := Query{Dir: dir, Model: "m", Effort: "low", Prompt: "hi", JSONSchema: `{"type":"object"}`}
	got, err := c.Ask(t.Context(), q)
	if err != nil || got != `{"n":4}` {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--output-format stream-json", "--no-session-persistence", "--strict-mcp-config", "--effort low", `--json-schema {"type":"object"}`, "-- hi"} {
		if !strings.Contains(string(args), flag) {
			t.Errorf("args %s missing %s", args, flag)
		}
	}
	t.Setenv("FAKE_EMPTY", "1")
	if got, err := c.Ask(t.Context(), q); err == nil {
		t.Errorf("Ask with no structured output = %q", got)
	}
}

func TestClaudeAskErrors(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}

	writeFake := func(t *testing.T, body string) (string, *Claude) {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "claude")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir, &Claude{Bin: bin}
	}

	t.Run("timeout", func(t *testing.T) {
		if _, err := exec.LookPath("sleep"); err != nil {
			t.Skip("sleep not on PATH")
		}
		dir, c := writeFake(t, "echo 'helper stderr' >&2\nsleep 5\n")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		_, err := c.Ask(ctx, Query{Dir: dir, Model: "m", Prompt: "hi"})
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("Ask returned after %v, want well before the 5s sleep ends", d)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want errors.Is(err, context.DeadlineExceeded)", err)
		}
		if _, ok := errors.AsType[*sh.Error](err); !ok {
			t.Errorf("err = %v, want *sh.Error in chain", err)
		}
		for _, want := range []string{"claude -p (helper)", "helper stderr"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err.Error() = %q, want it to contain %q", err.Error(), want)
			}
		}
	})

	t.Run("canceled", func(t *testing.T) {
		if _, err := exec.LookPath("sleep"); err != nil {
			t.Skip("sleep not on PATH")
		}
		ready := filepath.Join(t.TempDir(), "ready")
		// The child signals readiness after it has joined the process group.
		dir, c := writeFake(t, "(\necho 'canceled stderr' >&2\n: > '"+ready+"'\nexec sleep 5\n) &\nwait\n")
		done := make(chan struct{})
		defer func() { <-done }()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			defer close(done)
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(ready); err == nil {
					cancel()
					return
				}
			}
			cancel()
		}()
		start := time.Now()
		_, err := c.Ask(ctx, Query{Dir: dir, Model: "m", Prompt: "hi"})
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("Ask returned after %v, want soon after cancel", d)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want errors.Is(err, context.Canceled)", err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, unexpectedly matched context.DeadlineExceeded", err)
		}
		if _, ok := errors.AsType[*sh.Error](err); !ok {
			t.Errorf("err = %v, want *sh.Error in chain", err)
		}
		for _, want := range []string{"claude -p (helper)", "canceled stderr"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err.Error() = %q, want it to contain %q", err.Error(), want)
			}
		}
	})

	t.Run("non-zero exit", func(t *testing.T) {
		dir, c := writeFake(t, "echo 'bad flag' >&2\nexit 2\n")
		_, err := c.Ask(t.Context(), Query{Dir: dir, Model: "m", Prompt: "hi"})
		if err == nil {
			t.Fatal("Ask succeeded, want error")
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want no context error", err)
		}
		se, ok := errors.AsType[*sh.Error](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *sh.Error", err, err)
		}
		if err.Error() != se.Error() {
			t.Errorf("err.Error() = %q, want unwrapped sh.Error %q", err.Error(), se.Error())
		}
		for _, want := range []string{"claude -p (helper)", "bad flag"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err.Error() = %q, want it to contain %q", err.Error(), want)
			}
		}
	})
}
