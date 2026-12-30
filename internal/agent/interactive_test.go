package agent

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

// The files in testdata/session were recorded from the image's CLIs, each
// on its terminal against a local server that played the provider, with the
// lines the reader skips left out.
func session(name string) string { return filepath.Join("testdata", "session", name) }

func writeSession(t *testing.T, lines ...string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestClaudeReadSessionUsage(t *testing.T) {
	const msg = `{"type":"assistant","message":{"id":"a","model":"claude-opus-5-6","usage":{"input_tokens":11}}}`
	main := writeSession(t, msg, msg)
	sub := writeSession(t, `{"type":"assistant","message":{"id":"b","model":"other","usage":{"output_tokens":17}}}`)
	got, err := (&Claude{}).ReadSession(main, sub, filepath.Join(t.TempDir(), "missing.jsonl"))
	if err != nil || got.Err != nil || got.Usage.Input != 11 || got.ByModel["other"].Output != 17 || !got.Usage.NoPrice {
		t.Errorf("usage = %+v, %v", got, err)
	}
}

// A forked thread's running total counts the thread it left, whose own file
// is read too: each answer counts once.
func TestCodexReadSessionUsage(t *testing.T) {
	got, err := (&Codex{}).ReadSession(session("codex-fork.jsonl"), filepath.Join(t.TempDir(), "missing.jsonl"))
	want := agentrun.Usage{Input: 80, CacheRead: 120, Output: 40, NoPrice: true}
	if err != nil || got.Err != nil || got.Usage != want || got.ByModel["gpt-6.2-astra"] != want {
		t.Errorf("usage = %+v, %v; want %+v on gpt-6.2-astra", got, err, want)
	}
	// The model changed during the thread, and a count was written twice.
	const count = `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%},"last_token_usage":{"input_tokens":10}}}}`
	got, err = (&Codex{}).ReadSession(writeSession(t, `{"type":"session_meta","payload":{"id":"t"}}`,
		`{"type":"turn_context","payload":{"model":"a"}}`, strings.Replace(count, "%", "10", 1), strings.Replace(count, "%", "10", 1),
		`{"type":"turn_context","payload":{"model":"b"}}`, strings.Replace(count, "%", "25", 1)))
	if err != nil || got.ByModel["a"].Input != 10 || got.ByModel["b"].Input != 15 {
		t.Errorf("usage by model = %+v, %v; want 10 on a, 15 on b", got.ByModel, err)
	}
}

func TestReadSessionLimit(t *testing.T) {
	const (
		claudeOK     = `{"type":"assistant","timestamp":"2026-12-30T16:58:00Z","message":{"id":"z","model":"m","usage":{"output_tokens":1}}}`
		claudeBefore = `{"type":"assistant","timestamp":"2026-12-30T16:50:00Z","message":{"id":"z","model":"m","usage":{"output_tokens":1},"content":[{"type":"text","text":"usage limit reached"}]}}`
		claudeText   = `{"type":"assistant","timestamp":"2026-12-30T16:50:00Z","isApiErrorMessage":true,"message":{"id":"z","content":[{"type":"text","text":"You've hit your limit · resets 6pm (UTC)"}]}}`
		claudeOther  = `{"type":"assistant","timestamp":"2026-12-30T16:50:00Z","isApiErrorMessage":true,"apiErrorType":"api_error","message":{"id":"z","content":[{"type":"text","text":"API Error: 500"}]}}`
		codexOK      = `{"type":"event_msg","timestamp":"2026-12-30T16:58:00Z","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":1},"last_token_usage":{"output_tokens":1}}}}`
		codexText    = `{"type":"event_msg","timestamp":"2026-12-30T16:50:00Z","payload":{"type":"task_complete","error":{"message":"You've hit your usage limit. Try later or try again at 6:56 PM.","codex_error_info":"usage_limit_exceeded"}}}`
		codexNoReset = `{"type":"event_msg","timestamp":"2026-12-30T16:50:00Z","payload":{"type":"task_complete","error":{"message":"You've hit your usage limit.","codex_error_info":"usage_limit_exceeded"}}}`
		codexOther   = `{"type":"event_msg","timestamp":"2026-12-30T16:50:00Z","payload":{"type":"task_complete","error":{"message":"stream disconnected","codex_error_info":{"response_stream_disconnected":{"http_status_code":500}}}}}`
	)
	at := time.Date(2026, 12, 30, 16, 50, 0, 0, time.UTC)
	claude, codex := &Claude{}, &Codex{}
	for name, tc := range map[string]struct {
		live      Interactive
		files     []string
		at, reset time.Time // at zero: no limit
	}{
		"claude":                      {claude, []string{session("claude-limit.jsonl")}, time.Date(2026, 12, 30, 16, 57, 19, 657e6, time.UTC), time.Unix(1798657039, 0)},
		"claude answered since":       {claude, []string{session("claude-limit.jsonl"), writeSession(t, claudeOK)}, time.Time{}, time.Time{}},
		"claude answered before":      {claude, []string{session("claude-limit.jsonl"), writeSession(t, claudeBefore)}, time.Date(2026, 12, 30, 16, 57, 19, 657e6, time.UTC), time.Unix(1798657039, 0)},
		"claude's text only":          {claude, []string{writeSession(t, claudeText)}, at, time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)},
		"claude says usage limit":     {claude, []string{writeSession(t, claudeBefore)}, time.Time{}, time.Time{}},
		"claude's other error":        {claude, []string{writeSession(t, claudeOther)}, time.Time{}, time.Time{}},
		"codex":                       {codex, []string{session("codex-limit.jsonl")}, time.Date(2026, 12, 30, 16, 56, 37, 865e6, time.UTC), time.Unix(1798656997, 0)},
		"codex answered since":        {codex, []string{session("codex-limit.jsonl"), writeSession(t, codexOK)}, time.Time{}, time.Time{}},
		"codex answered in a fork":    {codex, []string{session("codex-limit.jsonl"), session("codex-fork.jsonl")}, time.Time{}, time.Time{}},
		"codex's text only":           {codex, []string{writeSession(t, codexText)}, at, time.Date(2026, 12, 30, 18, 56, 0, 0, time.UTC)},
		"codex's limit with no reset": {codex, []string{writeSession(t, codexNoReset)}, at, time.Time{}},
		"codex's other error":         {codex, []string{writeSession(t, codexOther)}, time.Time{}, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := tc.live.ReadSession(tc.files...)
			if err != nil {
				t.Fatal(err)
			}
			limit, ok := errors.AsType[*agentrun.LimitError](got.Err)
			if ok != !tc.at.IsZero() {
				t.Fatalf("limit = %v, want one: %v", got.Err, !tc.at.IsZero())
			}
			if ok && (!limit.At.Equal(tc.at) || !limit.Reset.Equal(tc.reset) || limit.Line == "") {
				t.Errorf("limit %q hit at %s until %s, want %s until %s", limit.Line, limit.At, limit.Reset, tc.at, tc.reset)
			}
		})
	}
}

// codexSession is a live planner's spec, with a plugin whose one skill is
// plan-beads.
func codexSession(t *testing.T) Spec {
	t.Helper()
	plugin := t.TempDir()
	skill := filepath.Join(plugin, "skills", "plan-beads")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: plan-beads\n---\nPlan with the lead.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return Spec{Model: "gpt", Effort: "high", Skill: "plan-beads", Prompt: "plan a goal", SystemPrompt: "Use the tools.", PluginDir: plugin,
		MCP: map[string][]string{container.SessionMCP: container.RelayCmd()}}
}

// A live Codex session has every permission, only the servers of its spec
// (no plugin's or app's, which come with the signed-in account), and the
// skill, the goal and the plugin's paths in the container as its prompt.
func TestCodexInteractiveArgs(t *testing.T) {
	s := codexSession(t)
	args, err := (&Codex{}).InteractiveArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(args[:6], []string{"codex", "-m", "gpt", "--dangerously-bypass-approvals-and-sandbox", "--no-daemon", "-C"}) || args[6] != container.RepoDir {
		t.Errorf("command %q", args[:7])
	}
	dash := slices.Index(args, "--")
	if dash != len(args)-2 {
		t.Fatalf("want the prompt alone after --: %q", args)
	}
	flags, prompt := args[:dash], args[dash+1]
	for _, bad := range []string{"-s", "--sandbox", "-a", "--ask-for-approval", "exec"} {
		if slices.Contains(flags, bad) {
			t.Errorf("%s in %q", bad, flags)
		}
	}
	var disabled []string
	var config strings.Builder
	for i, a := range flags {
		switch a {
		case "--disable":
			disabled = append(disabled, flags[i+1])
		case "-c":
			config.WriteString(flags[i+1] + "\n")
		}
	}
	if !slices.Equal(disabled, []string{"plugins", "apps", "hooks"}) {
		t.Errorf("features off: %q", disabled)
	}
	var got struct {
		Effort  string `toml:"model_reasoning_effort"`
		Servers map[string]struct {
			Command string
			Args    []string
		} `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(config.String(), &got); err != nil {
		t.Fatalf("%v in the settings:\n%s", err, config.String())
	}
	server := got.Servers[container.SessionMCP]
	if len(got.Servers) != 1 || !reflect.DeepEqual(append([]string{server.Command}, server.Args...), container.RelayCmd()) {
		t.Errorf("MCP servers %+v, want the relay alone", got.Servers)
	}
	if got.Effort != "high" {
		t.Errorf("effort %q", got.Effort)
	}
	for _, want := range []string{"Use the tools.", "Base directory for this skill: " + container.PluginDir + "/skills/plan-beads", "Plan with the lead.", "ARGUMENTS: plan a goal"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("no %q in the prompt:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, s.PluginDir) {
		t.Errorf("the prompt names the host's plugin folder:\n%s", prompt)
	}
	s.MCP = map[string][]string{"door": nil}
	if _, err := (&Codex{}).InteractiveArgs(s); err == nil {
		t.Error("an MCP server with no command was accepted")
	}
	s.MCP, s.Subagents = nil, map[string]Subagent{"a": {}}
	if _, err := (&Codex{}).InteractiveArgs(s); err == nil {
		t.Error("subagents were dropped without a word")
	}
}

func TestCodexInteractiveRunsInAContainer(t *testing.T) {
	s := codexSession(t)
	const name = "factory-x.plan-agent-00000000"
	if _, err := (&Codex{}).Interactive(s, name, true); !errors.Is(err, errUncontained) {
		t.Fatalf("a session with no container = %v, want errUncontained", err)
	}
	s.Container = &Container{Image: "img", RunID: "x.plan", Mirror: "/mirrors/x", Limits: container.Limits{CPUs: 1, Memory: "1g", PIDs: 10},
		ClaudeAuth: "claude-vol", CodexAuth: "codex-vol"}
	cmd, err := (&Codex{}).Interactive(s, name, true)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(cmd.Args, " ")
	for _, want := range []string{"docker run --rm --init --interactive --tty", "--network " + container.Network, "--env CODEX_HOME",
		"src=run-x.plan,dst=" + container.CodexHomeTarget + ",volume-subpath=" + container.CodexHome,
		"src=run-x.plan,dst=/etc/codex,volume-subpath=" + container.CodexSystem,
		"src=claude-vol,dst=" + container.ClaudeAuthTarget + ",readonly", " codex -m gpt "} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in\n%s", want, line)
		}
	}
	if strings.Contains(line, "codex-vol") {
		t.Errorf("the sign-in volume itself is in the session:\n%s", line)
	}
}
