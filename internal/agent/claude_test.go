package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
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
	a, err := (&Claude{}).InteractiveArgs(Spec{Dir: "/repo", Model: "m", Effort: "max"})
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

// The planner's session has every permission in its container: no tool
// list, no restricted mode, no sandbox settings and no prompt to answer,
// with the image's plugin, its MCP servers alone, and the prompt after "--".
func TestInteractiveArgs(t *testing.T) {
	got, err := (&Claude{}).InteractiveArgs(Spec{Dir: "/repo", Model: "opus", PluginDir: "/p", Skill: "plan-beads", SessionID: "sid",
		SystemPrompt: "hi", MCP: map[string][]string{"door": {"sh", "-c", "relay"}},
		Subagents: map[string]Subagent{"a": {Description: "A", Prompt: "be a", DisallowedTools: []string{"mcp__door__x"}}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "--model", "opus", "--strict-mcp-config", "--permission-mode", "bypassPermissions", "--session-id", "sid",
		"--agents", `{"a":{"description":"A","prompt":"be a","disallowedTools":["mcp__door__x"]}}`,
		"--plugin-dir", container.PluginDir,
		"--mcp-config", `{"mcpServers":{"door":{"args":["-c","relay"],"command":"sh","type":"stdio"}}}`,
		"--append-system-prompt", "hi", "--", "/factory:plan-beads"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for _, flag := range []string{"--restricted", "--tools", "--allowedTools", "--settings", "--agent"} {
		if slices.Contains(got, flag) {
			t.Errorf("%s confines a session whose container is the boundary: %q", flag, got)
		}
	}
	if _, err := (&Claude{}).InteractiveArgs(Spec{MCP: map[string][]string{"door": nil}}); err == nil {
		t.Error("an MCP server with no command was accepted")
	}
}

// The live session runs only in a container: on the runs' network, with the
// run volume, the mirror read-only and no other host folder, no factory
// home label for a dispatcher's sweep to select, every sign-in its
// container holds, and no credential in its environment but their names.
func TestInteractiveRunsInAContainer(t *testing.T) {
	if _, err := (&Claude{}).Interactive(Spec{Model: "m"}, "factory-x.plan-agent-00000000", true); !errors.Is(err, errUncontained) {
		t.Fatalf("a session with no container = %v, want errUncontained", err)
	}
	t.Setenv("GH_TOKEN", "secret")
	t.Setenv("DOCKER_HOST", "unix:///d.sock")
	c := &Container{Image: "img", RunID: "x.plan", Mirror: "/mirrors/x", Limits: container.Limits{CPUs: 1, Memory: "1g", PIDs: 10},
		ClaudeAuth: "claude-vol", AgyAuth: "agy-vol", CodexAuth: "codex-vol"}
	name := "factory-x.plan-agent-00000000"
	cmd, err := (&Claude{}).Interactive(Spec{Model: "m", Container: c, MCP: map[string][]string{"factory": container.RelayCmd()}}, name, true)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(cmd.Args, " ")
	for _, want := range []string{"docker run --rm --init --interactive --tty --detach-keys " + container.SessionDetachKeys + " --name " + name,
		"--label " + container.RunLabel + "=x.plan", "--network " + container.Network, "--cap-drop NET_RAW",
		"--mount type=volume,src=run-x.plan,dst=/work", "--mount type=bind,src=/mirrors/x,dst=/mirror,readonly",
		"--mount type=volume,src=claude-vol,dst=" + container.ClaudeAuthTarget + ",readonly",
		"--mount type=volume,src=run-x.plan,dst=" + container.AgyHomeTarget + ",volume-subpath=" + container.AgyHome,
		"--mount type=volume,src=run-x.plan,dst=" + container.CodexHomeTarget + ",volume-subpath=" + container.CodexHome,
		"--env CLAUDE_CONFIG_DIR", "--env CODEX_HOME", "--env TZ ", "--workdir /work/repo img sh -c", "--permission-mode bypassPermissions"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in\n%s", want, line)
		}
	}
	for _, bad := range []string{container.HomeLabel, "docker.sock", "--privileged", "--network host", "--cap-add", "GH_TOKEN", "ctrl-p"} {
		if strings.Contains(line, bad) {
			t.Errorf("%q in\n%s", bad, line)
		}
	}
	if n := strings.Count(line, "type=bind"); n != 1 {
		t.Errorf("%d host folders mounted, want the mirror alone:\n%s", n, line)
	}
	if slices.ContainsFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, "GH_TOKEN=") }) {
		t.Errorf("the docker CLI's environment carries a GitHub token: %q", cmd.Env)
	}
}

// A container holding other providers' sign-ins, a planner's, mounts and
// names each for a run of any provider; a run's own is its backend's.
func TestOtherSignIns(t *testing.T) {
	all := &Container{RunID: "r", ClaudeAuth: "c", AgyAuth: "a", CodexAuth: "x"}
	for own, want := range map[string][]string{
		"claude": {"AGY_CLI_DISABLE_AUTO_UPDATE=1", "CODEX_HOME=" + container.CodexHomeTarget},
		"agy":    {container.ClaudeConfigVar, "CODEX_HOME=" + container.CodexHomeTarget},
		"codex":  {container.ClaudeConfigVar, "AGY_CLI_DISABLE_AUTO_UPDATE=1"},
	} {
		cmd, vars, mounts := all.others(own, []string{"run"}, nil, nil)
		if !slices.Equal(vars, want) || len(mounts) != 2 {
			t.Errorf("%s: vars %q mounts %+v, want %q and two mounts", own, vars, mounts, want)
		}
		if token := !slices.Equal(cmd, []string{"run"}); token != (own != "claude") {
			t.Errorf("%s: command %q", own, cmd)
		}
		if !all.has(own, "codex") && own != "codex" {
			t.Errorf("%s: a refreshed codex sign-in would not be saved", own)
		}
	}
	for _, own := range []string{"claude", "agy", "codex"} {
		only := &Container{RunID: "r"}
		switch own {
		case "claude":
			only.ClaudeAuth = "c"
		case "agy":
			only.AgyAuth = "a"
		case "codex":
			only.CodexAuth = "x"
		}
		cmd, vars, mounts := only.others(own, []string{"run"}, nil, nil)
		if len(cmd) != 1 || len(vars) != 0 || len(mounts) != 0 {
			t.Errorf("%s with its own sign-in alone got %q %q %+v", own, cmd, vars, mounts)
		}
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
