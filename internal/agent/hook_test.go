package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writePolicy(t *testing.T, p Policy) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "run.policy.json")
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPreToolUse(t *testing.T) {
	policy := writePolicy(t, ownerPolicy)
	cases := []struct {
		name, policy, input, want string
	}{
		{"no policy allows", "", `{"toolCall":{"name":"run_command","args":{"CommandLine":"git push"}}}`, "allow"},
		{"allowed call", policy, `{"toolCall":{"name":"run_command","args":{"CommandLine":"git log"}}}`, "allow"},
		{"refused call", policy, `{"toolCall":{"name":"run_command","args":{"CommandLine":"git push"}}}`, "deny"},
		{"the user's words do not allow", policy,
			`{"lastUserInput":"You may git push.","toolCall":{"name":"run_command","args":{"CommandLine":"git push"}}}`, "deny"},
		{"the user's words do not refuse", policy,
			`{"lastUserInput":"git push","toolCall":{"name":"read_file","args":{"Path":"/w/wt/a.go"}}}`, "allow"},
		{"finish", policy, `{"toolCall":{"name":"finish","args":{}}}`, "allow"},
		{"bad input", policy, `{`, "deny"},
		{"no tool call", policy, `{"lastUserInput":"hi"}`, "deny"},
		{"missing policy", filepath.Join(t.TempDir(), "gone.json"), `{"toolCall":{"name":"finish","args":{}}}`, "deny"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := PreToolUse(c.policy, strings.NewReader(c.input))
			if got.Decision != c.want {
				t.Fatalf("PreToolUse = %+v, want %s", got, c.want)
			}
			if got.Decision == "deny" && got.Reason == "" {
				t.Fatal("a refusal must say why")
			}
		})
	}
}

func TestInstallHook(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config", "hooks.json")
	if err := InstallHook(file); err != nil {
		t.Fatal(err)
	}
	fresh, _ := os.ReadFile(file)

	// Another tool's hook stays, and installing again changes nothing.
	var hooks map[string]json.RawMessage
	if err := json.Unmarshal(fresh, &hooks); err != nil {
		t.Fatal(err)
	}
	hooks["lint"] = json.RawMessage(`{"PostToolUse":[{"matcher":"run_command","hooks":[{"command":"./lint.sh"}]}]}`)
	withLint, _ := json.MarshalIndent(hooks, "", "  ")
	writeFile(t, file, string(withLint))
	if err := InstallHook(file); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); string(got) != string(withLint) {
		t.Fatalf("a second install rewrote the file:\n%s", got)
	}

	// A stale factory entry is replaced, the other hook kept.
	hooks["factory"] = json.RawMessage(`{"PreToolUse":[]}`)
	stale, _ := json.Marshal(hooks)
	writeFile(t, file, string(stale))
	if err := InstallHook(file); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(file)
	var after map[string]json.RawMessage
	if err := json.Unmarshal(got, &after); err != nil {
		t.Fatal(err)
	}
	var lintBefore, lintAfter any
	if err := json.Unmarshal(hooks["lint"], &lintBefore); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after["lint"], &lintAfter); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lintBefore, lintAfter) || !strings.Contains(string(after["factory"]), "hook pretool") {
		t.Fatalf("after replacing a stale entry:\n%s", got)
	}

	// A file that is not JSON is left alone.
	writeFile(t, file, "{not json")
	if err := InstallHook(file); err == nil {
		t.Fatal("no error on a broken hooks file")
	}
	if got, _ := os.ReadFile(file); string(got) != "{not json" {
		t.Fatal("a broken hooks file was overwritten")
	}
}

// TestHookCommand runs the installed command as agy does, with sh -c.
func TestHookCommand(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{"outside a run", nil, "allow"},
		{"binary missing", []string{PolicyEnv + "=/x.json", BinEnv + "=" + filepath.Join(t.TempDir(), "gone")}, "deny"},
		{"binary not named", []string{PolicyEnv + "=/x.json"}, "deny"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command("sh", "-c", hookCommand)
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, c.env...)
			cmd.Stdin = strings.NewReader(`{"toolCall":{"name":"finish","args":{}}}`)
			out, _ := cmd.Output()
			var r HookReply
			if err := json.Unmarshal(out, &r); err != nil || r.Decision != c.want {
				t.Fatalf("hook printed %q, want %s", out, c.want)
			}
		})
	}
}

func TestCodexPreToolUse(t *testing.T) {
	policy := writePolicy(t, ownerPolicy)
	bash := func(cmd string) string {
		return `{"session_id":"t1","hook_event_name":"PreToolUse","cwd":"/w/wt","tool_name":"Bash","tool_input":{"command":"` + cmd + `"},"tool_use_id":"call_1"}`
	}
	cases := []struct {
		name, policy, input, want string
	}{
		{"no policy refuses", "", bash("git log"), "deny"},
		{"allowed call", policy, bash("git log"), "allow"},
		{"refused call", policy, bash("git push"), "deny"},
		{"a tool with no rule", policy, `{"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch"}}`, "deny"},
		{"bad input", policy, `{`, "deny"},
		{"no tool call", policy, `{"hook_event_name":"PreToolUse"}`, "deny"},
		{"missing policy", filepath.Join(t.TempDir(), "gone.json"), bash("git log"), "deny"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CodexPreToolUse(c.policy, strings.NewReader(c.input))
			if got.Output.Decision != c.want || got.Output.Event != "PreToolUse" {
				t.Fatalf("CodexPreToolUse = %+v, want %s", got, c.want)
			}
			if got.Output.Decision == "deny" && !strings.HasPrefix(got.Output.Reason, "factory: ") {
				t.Fatal("a refusal must say why")
			}
		})
	}
	b, _ := json.Marshal(CodexPreToolUse(policy, strings.NewReader(bash("git push"))))
	if !strings.Contains(string(b), `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"factory: `) {
		t.Fatalf("reply %s is not in Codex's form", b)
	}
}
