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
)

func TestParseLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	os.WriteFile(p, []byte(`No conversation found with session ID: abc
{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"abc","errors":["No conversation found with session ID: abc"]}
`), 0o644)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if !errors.Is(r.Err, agentrun.ErrSessionNotFound) || !r.IsError || (limitOf(r) != nil) {
		t.Fatalf("%+v", r)
	}
	os.WriteFile(p, []byte(`{"type":"assistant"}
{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1796200000","session_id":"s"}
`), 0o644)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil || resetOf(r).Unix() != 1796200000 {
		t.Fatalf("%+v", r)
	}
	// A limit word in the agent's normal final message is not a limit.
	os.WriteFile(p, []byte(`{"type":"result","is_error":false,"result":"Added retry for the rate limit response","session_id":"s"}
`), 0o644)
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
	os.WriteFile(p, []byte(`{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400,"rateLimitType":"five_hour"},"session_id":"s"}
{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)"}]},"error":"rate_limit","session_id":"s"}
{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error_type":"rate_limit_error","api_error":"usage_limit_reached","result":"You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)","session_id":"s"}
`), 0o644)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil || resetOf(r).Unix() != 1796225400 {
		t.Fatalf("%+v", r)
	}
	// Typed error with a wording no pattern knows, and no event: still a limit.
	os.WriteFile(p, []byte(`{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"agentrun.Quota spent","session_id":"s"}
`), 0o644)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil {
		t.Fatalf("%+v", r)
	}
	// A limit hit earlier, then a resumed turn that succeeds: not a limit.
	os.WriteFile(p, []byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400},"session_id":"s"}
{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"agentrun.Quota spent","session_id":"s"}
{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
`), 0o644)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if (limitOf(r) != nil) || r.Structured == nil {
		t.Fatalf("%+v", r)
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
		{"resumed-after-trailing-stderr-open.jsonl", false, done},
		{"resumed-open-limit.jsonl", true, done},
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
	os.WriteFile(p, []byte(`{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s-1"}
{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"output_tokens":5}},"session_id":"s-1"}
`), 0o644)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if r.SessionID != "s-1" || r.Structured != nil || r.Usage.Input != 10 {
		t.Fatalf("%+v", r)
	}
}

func TestParseLogStructured(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	// A run, then a repair turn resumed into the same log: the last result wins.
	os.WriteFile(p, []byte(`{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","result":"I could not","session_id":"s"}
`), 0o644)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if r.Structured != nil || r.Model != "claude-opus-x" {
		t.Fatalf("%+v", r)
	}
	os.WriteFile(p, []byte(`{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
`), 0o644)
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

func TestLimitReset(t *testing.T) {
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.Local)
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

// The command line of each run the factory starts, as it was when the
// dispatcher wrote the slash command into the prompt itself. A run that is
// not confined starts in the sandbox: its settings stand in for --add-dir and
// for the file tools.
func TestArgs(t *testing.T) {
	job := Spec{Dir: "/w/b-1", Model: "claude-opus-5-5", Skill: "implement-bead", Prompt: "/r/brief.md", SessionID: "s-1", JSONSchema: "{}",
		AddDirs: []string{"/r", "/w"}, AllowedTools: []string{"Read", "Edit", "Write", "Bash"}, DisallowedTools: []string{"Bash(bd:*)"}, PluginDir: "/p"}
	repair := Spec{Dir: "/w/b-1", Model: "claude-opus-5-5", Prompt: "Your result was rejected.", SessionID: "s-1", Resume: true, JSONSchema: "{}"}
	for _, c := range []struct {
		name string
		spec Spec
		want []string
	}{
		{"job", job,
			[]string{"-p", "--model", "claude-opus-5-5", "--output-format", "stream-json", "--verbose", "--session-id", "s-1", "--plugin-dir", "/p",
				"--setting-sources", "user", "--strict-mcp-config", "--settings", claudeSandbox(job), "--json-schema", "{}",
				"--append-system-prompt", SandboxNote, "--disallowedTools", "Bash(bd:*)", "--allowedTools", "Bash", "--", "/factory:implement-bead /r/brief.md"}},
		{"repair turn", repair,
			[]string{"-p", "--model", "claude-opus-5-5", "--output-format", "stream-json", "--verbose", "--resume", "s-1",
				"--setting-sources", "user", "--strict-mcp-config", "--settings", claudeSandbox(repair), "--json-schema", "{}",
				"--append-system-prompt", SandboxNote, "--", "Your result was rejected."}},
		{"headless owner", Spec{Model: "claude-opus-5-5", Skill: "plan-beads", Prompt: "plan x", SessionID: "s-2", PluginDir: "/p",
			Confined: true, Tools: []string{"Read"}, AllowedTools: []string{"Read"}},
			[]string{"-p", "--model", "claude-opus-5-5", "--output-format", "stream-json", "--verbose", "--session-id", "s-2", "--plugin-dir", "/p",
				"--tools", "Read", "--permission-mode", "dontAsk", "--strict-mcp-config", "--allowedTools", "Read", "--", "/factory:plan-beads plan x"}},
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
	// A skill with no arguments is the bare slash command.
	got := (&Claude{}).InteractiveArgs(Spec{Model: "claude-opus-5-5", Skill: "plan-beads", PluginDir: "/p"})
	if want := []string{"--model", "claude-opus-5-5", "--plugin-dir", "/p", "--", "/factory:plan-beads"}; !slices.Equal(got, want) {
		t.Errorf("interactive: got %q, want %q", got, want)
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

func TestInteractiveArgs(t *testing.T) {
	got := (&Claude{}).InteractiveArgs(Spec{Model: "opus", PluginDir: "/p", Skill: "plan-beads",
		Confined: true, Tools: []string{"Read", "Bash"}, AllowedTools: []string{"Bash(bd list:*)"}, SystemPrompt: "hi"})
	want := []string{"--model", "opus", "--plugin-dir", "/p", "--tools", "Read,Bash", "--permission-mode", "default",
		"--settings", refuseAsks, "--strict-mcp-config", "--append-system-prompt", "hi", "--allowedTools", "Bash(bd list:*)", "--", "/factory:plan-beads"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if a := (&Claude{}).Args(Spec{Model: "m", Prompt: "p"}); slices.Contains(a, "--tools") || slices.Contains(a, "--permission-mode") {
		t.Errorf("an unconfined run is confined: %q", a)
	}
}

// refuseAsks must be settings Claude Code reads, whose hook prints a refusal
// for every prompt but the question dialog's.
func TestRefuseAsks(t *testing.T) {
	var settings struct {
		Hooks struct {
			PermissionRequest []struct {
				Matcher string
				Hooks   []struct{ Type, Command string }
			}
		}
	}
	if err := json.Unmarshal([]byte(refuseAsks), &settings); err != nil {
		t.Fatal(err)
	}
	if n := len(settings.Hooks.PermissionRequest); n != 1 {
		t.Fatalf("%d PermissionRequest matchers", n)
	}
	m := settings.Hooks.PermissionRequest[0]
	if m.Matcher != "^(?!AskUserQuestion$).*" || len(m.Hooks) != 1 || m.Hooks[0].Type != "command" {
		t.Fatalf("hook: %+v", m)
	}
	out, err := exec.Command("sh", "-c", m.Hooks[0].Command).Output()
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		HookSpecificOutput struct {
			HookEventName string
			Decision      struct{ Behavior, Message string }
		}
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		t.Fatalf("hook output %q: %v", out, err)
	}
	if h := reply.HookSpecificOutput; h.HookEventName != "PermissionRequest" || h.Decision.Behavior != "deny" || h.Decision.Message == "" {
		t.Errorf("hook output: %+v", h)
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
	a, b := start(Spec{Model: "m", Prompt: "p"}), start(Spec{Model: "m", Prompt: "p"})
	if len(a.SessionID) != 36 || a.SessionID == b.SessionID {
		t.Errorf("new sessions %q and %q", a.SessionID, b.SessionID)
	}
	if got := start(Spec{Model: "m", Prompt: "p", SessionID: "s-1", Resume: true}).SessionID; got != "s-1" {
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
	got, err := c.Ask(t.Context(), dir, "m", "hi", `{"type":"object"}`)
	if err != nil || got != `{"n":4}` {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	if args, _ := os.ReadFile(filepath.Join(dir, "args")); !strings.Contains(string(args), `--output-format json --json-schema {"type":"object"} -- hi`) {
		t.Errorf("args %s", args)
	}
	t.Setenv("FAKE_EMPTY", "1")
	if got, err := c.Ask(t.Context(), dir, "m", "hi", `{"type":"object"}`); err == nil {
		t.Errorf("Ask with no structured output = %q", got)
	}
}
