package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// HookReply is a PreToolUse hook's answer to agy.
type HookReply struct {
	Decision string `json:"decision"` // "allow" or "deny"
	Reason   string `json:"reason,omitempty"`
}

// PreToolUse answers agy's PreToolUse hook: the call in the hook's input
// in, judged against the policy in policyFile. With no policy file, outside
// a factory run, it allows everything. It judges only the tool call: the
// rest of the input (lastUserInput among it) is the agent's to write. Any
// error refuses the call.
func PreToolUse(policyFile string, in io.Reader) HookReply {
	if policyFile == "" {
		return HookReply{Decision: "allow"}
	}
	ok, why := judgeHook(policyFile, in, func(in io.Reader) (*ToolCall, error) {
		var input struct {
			ToolCall *ToolCall `json:"toolCall"`
		}
		err := json.NewDecoder(in).Decode(&input)
		return input.ToolCall, err
	})
	if !ok {
		return HookReply{Decision: "deny", Reason: why}
	}
	return HookReply{Decision: "allow"}
}

// CodexHookReply is a PreToolUse hook's answer to Codex, in Claude Code's
// form.
type CodexHookReply struct {
	Output CodexDecision `json:"hookSpecificOutput"`
}

// CodexDecision is the decision in a CodexHookReply.
type CodexDecision struct {
	Event    string `json:"hookEventName"`      // "PreToolUse"
	Decision string `json:"permissionDecision"` // "allow" or "deny"
	Reason   string `json:"permissionDecisionReason,omitempty"`
}

// CodexPreToolUse answers Codex's PreToolUse hook: the call in the hook's
// input in (tool_name and tool_input), judged against the policy in
// policyFile. The hook is configured only for a factory run, so a missing
// policy refuses, as does any error.
func CodexPreToolUse(policyFile string, in io.Reader) CodexHookReply {
	reply := func(decision, why string) CodexHookReply {
		return CodexHookReply{CodexDecision{Event: "PreToolUse", Decision: decision, Reason: why}}
	}
	if policyFile == "" {
		return reply("deny", "factory: no policy names what this run may do ("+PolicyEnv+" is unset)")
	}
	ok, why := judgeHook(policyFile, in, func(in io.Reader) (*ToolCall, error) {
		var input struct {
			Tool  string         `json:"tool_name"`
			Input map[string]any `json:"tool_input"`
		}
		if err := json.NewDecoder(in).Decode(&input); err != nil {
			return nil, err
		}
		return &ToolCall{Name: input.Tool, Args: input.Input}, nil
	})
	if !ok {
		return reply("deny", why)
	}
	return reply("allow", "")
}

// judgeHook judges the tool call that read finds in a hook's input in
// against the policy in policyFile, and says why it is refused.
func judgeHook(policyFile string, in io.Reader, read func(io.Reader) (*ToolCall, error)) (bool, string) {
	p, err := LoadPolicy(policyFile)
	if err != nil {
		return false, "factory: cannot read this run's policy: " + err.Error()
	}
	call, err := read(in)
	if err != nil {
		return false, "factory: cannot read the hook input: " + err.Error()
	}
	if call == nil || call.Name == "" {
		return false, "factory: the hook input has no tool call"
	}
	if ok, why := p.Judge(*call); !ok {
		return false, "factory: " + why
	}
	return true, ""
}

// BinEnv names the factory binary in a run's environment, for the hook.
const BinEnv = "FACTORY_BIN"

// hookName is the factory's entry in agy's hooks file.
const hookName = "factory"

// hookCommand is the same everywhere, so installing it once serves every
// factory binary: the run's environment names the binary and the policy.
// Outside a factory run it allows without starting anything. If the hook
// fails, it refuses: agy lets a call through on empty output.
var hookCommand = `if [ -z "$` + PolicyEnv + `" ]; then echo '{"decision":"allow"}'; else "$` + BinEnv +
	`" hook pretool || echo '{"decision":"deny","reason":"factory hook pretool failed"}'; fi`

// HooksFile is agy's global hooks file.
func HooksFile() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "config", "hooks.json"), nil
}

// InstallHook puts the factory's PreToolUse hook in agy's hooks file,
// leaving every other hook there as it is. It writes only when the hook is
// missing or differs.
func InstallHook(file string) error {
	entry, err := json.Marshal(map[string]any{"PreToolUse": []any{map[string]any{
		"matcher": "*",
		"hooks":   []any{map[string]any{"type": "command", "command": hookCommand}},
	}}})
	if err != nil {
		return err
	}
	hooks := map[string]json.RawMessage{}
	b, err := os.ReadFile(file)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return err
	case len(bytes.TrimSpace(b)) > 0:
		if err := json.Unmarshal(b, &hooks); err != nil {
			return fmt.Errorf("%s: %w (fix it, then the factory adds its hook)", file, err)
		}
	}
	if old, ok := hooks[hookName]; ok {
		var a, b any
		if json.Unmarshal(old, &a) == nil && json.Unmarshal(entry, &b) == nil && jsonEqual(a, b) {
			return nil
		}
	}
	hooks[hookName] = entry
	out, err := json.MarshalIndent(hooks, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp := file + ".factory-tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func jsonEqual(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}
