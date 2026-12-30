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
