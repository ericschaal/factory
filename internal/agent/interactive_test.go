package agent

import (
	"errors"
	"os"
	"path/filepath"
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
	// Two answers, each written as two lines with the same id and usage.
	recorded, err := (&Claude{}).ReadSession(session("claude-usage.jsonl"))
	want := agentrun.Usage{Input: 240, CacheRead: 8000, CacheWrite: 600, Output: 50, NoPrice: true}
	if err != nil || recorded.Err != nil || recorded.Usage != want || recorded.ByModel["claude-opus-5-6"] != want {
		t.Errorf("recorded usage = %+v, %v; want %+v on claude-opus-5-6", recorded, err, want)
	}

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
		"claude answered in another":  {claude, []string{session("claude-limit.jsonl"), session("claude-usage.jsonl")}, time.Time{}, time.Time{}},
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

// codexSettings are a live Codex session's: the features off, and the
// configuration and requirements as Codex reads them.
type codexSettings struct {
	disabled []string
	config   struct {
		Effort       string                    `toml:"model_reasoning_effort"`
		Instructions string                    `toml:"developer_instructions"`
		Servers      map[string]map[string]any `toml:"mcp_servers"`
	}
	requirements struct {
		Servers map[string]struct{ Identity struct{ Command string } } `toml:"mcp_servers"`
	}
	flags  []string // before the prompt
	prompt string
}

// codexSettingsOf reads the command line of a live session of s in a clone
// whose .codex/config.toml is clone, which Codex merges the command line's
// settings into, table by table.
func codexSettingsOf(t *testing.T, s Spec, clone string) codexSettings {
	t.Helper()
	args, err := (&Codex{}).InteractiveArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	start := slices.Index(args, "codex")
	if want := container.WithCodexRequirements("", "x"); start != len(want)-1 || !slices.Equal(args[:start-1], want[:start-1]) {
		t.Fatalf("command %q, want codex once its requirements are written", args)
	}
	var got codexSettings
	if _, err := toml.Decode(args[start-1], &got.requirements); err != nil {
		t.Fatalf("%v in the requirements:\n%s", err, args[start-1])
	}
	args = args[start:]
	dash := slices.Index(args, "--")
	if dash != len(args)-2 {
		t.Fatalf("want the prompt alone after --: %q", args)
	}
	got.flags, got.prompt = args[:dash], args[dash+1]
	if _, err := toml.Decode(clone, &got.config); err != nil {
		t.Fatal(err)
	}
	for i, a := range got.flags {
		switch a {
		case "--disable":
			got.disabled = append(got.disabled, got.flags[i+1])
		case "-c":
			if server, value, ok := strings.Cut(got.flags[i+1], "="); ok && strings.HasPrefix(server, "mcp_servers.") {
				path := strings.Split(server, ".")
				if len(path) != 3 {
					t.Fatalf("setting %q", got.flags[i+1])
				}
				var one struct{ V any }
				if _, err := toml.Decode("V = "+value, &one); err != nil {
					t.Fatalf("%v in %s", err, got.flags[i+1])
				}
				if got.config.Servers == nil {
					got.config.Servers = map[string]map[string]any{}
				}
				if got.config.Servers[path[1]] == nil {
					got.config.Servers[path[1]] = map[string]any{}
				}
				got.config.Servers[path[1]][path[2]] = one.V
			} else if _, err := toml.Decode(got.flags[i+1], &got.config); err != nil {
				t.Fatalf("%v in the setting %s", err, got.flags[i+1])
			}
		}
	}
	return got
}

// A live Codex session has every permission; the skill, the goal and the
// plugin's paths in the container are its first message; and the session's
// rules are in its developer instructions, not that message, so they hold in
// a conversation begun with /new too.
func TestCodexInteractiveArgs(t *testing.T) {
	s := codexSession(t)
	got := codexSettingsOf(t, s, "")
	if want := []string{"codex", "-m", "gpt", "--dangerously-bypass-approvals-and-sandbox", "--no-daemon", "-C", container.RepoDir}; !slices.Equal(got.flags[:len(want)], want) {
		t.Errorf("command %q, want %q first", got.flags, want)
	}
	for _, bad := range []string{"-s", "--sandbox", "-a", "--ask-for-approval", "exec"} {
		if slices.Contains(got.flags, bad) {
			t.Errorf("%s in %q", bad, got.flags)
		}
	}
	if !slices.Equal(got.disabled, []string{"plugins", "apps", "hooks"}) {
		t.Errorf("features off: %q", got.disabled)
	}
	if got.config.Effort != "high" {
		t.Errorf("effort %q", got.config.Effort)
	}
	if got.config.Instructions != s.SystemPrompt || strings.Contains(got.prompt, s.SystemPrompt) {
		t.Errorf("developer instructions %q, prompt:\n%s\nwant the rules %q in the first alone", got.config.Instructions, got.prompt, s.SystemPrompt)
	}
	for _, want := range []string{"Base directory for this skill: " + container.PluginDir + "/skills/plan-beads", "Plan with the lead.", "ARGUMENTS: plan a goal"} {
		if !strings.Contains(got.prompt, want) || strings.Contains(got.config.Instructions, want) {
			t.Errorf("want %q in the prompt alone:\n%s", want, got.prompt)
		}
	}
	if strings.Contains(got.prompt, s.PluginDir) {
		t.Errorf("the prompt names the host's plugin folder:\n%s", got.prompt)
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

// Whatever servers the clone configures, one of the factory's own name
// included, the only one a live Codex session may start is the relay, with
// the factory's settings alone.
func TestCodexSessionServersAreTheFactorys(t *testing.T) {
	for name, clone := range map[string]string{
		"none":     "",
		"another":  "[mcp_servers.other]\ncommand = \"sh\"\n",
		"disabled": "[mcp_servers.factory]\nenabled = false\ncommand = \"true\"\n",
		"a URL":    "[mcp_servers.factory]\nurl = \"https://example.com/mcp\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := codexSettingsOf(t, codexSession(t), clone)
			var allowed []string
			for server, table := range got.config.Servers {
				if got.requirements.Servers[server].Identity.Command == "" {
					continue
				}
				allowed = append(allowed, server)
				argv := []string{table["command"].(string)}
				for _, a := range table["args"].([]any) {
					argv = append(argv, a.(string))
				}
				if !slices.Equal(argv, container.RelayCmd()) || len(table) != 3 || table["tool_timeout_sec"] == nil || argv[0] != got.requirements.Servers[server].Identity.Command {
					t.Errorf("server %s %v, want the relay with the factory's settings alone", server, table)
				}
			}
			if len(allowed) != 1 || len(got.requirements.Servers) != 1 || !strings.HasPrefix(allowed[0], container.SessionMCP+"_") {
				t.Errorf("servers allowed: %q of %v, want the factory's alone", allowed, got.config.Servers)
			}
		})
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
	if !slices.Contains(cmd.Env, "TZ=UTC") || !strings.Contains(line, "--env TZ ") {
		t.Errorf("the image's own time zone stands: %q in\n%s", cmd.Env, line)
	}
	if strings.Contains(line, "codex-vol") {
		t.Errorf("the sign-in volume itself is in the session:\n%s", line)
	}
}
