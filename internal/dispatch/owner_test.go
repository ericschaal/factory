package dispatch

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/door"
)

// The product owner runs with every permission in its container, so it has
// no tool list; it reaches git, bd and GitHub only through the door, whose
// server stays on the host behind the container's relay.
func TestOwnerSession(t *testing.T) {
	r := &Repo{PluginDir: "/plugin"}
	s := OwnerSession(r, "claude:opus@high", "")
	if s.Model != "opus" || s.Effort != "high" || s.PluginDir != r.PluginDir {
		t.Errorf("model %q, effort %q, plugin %q", s.Model, s.Effort, s.PluginDir)
	}
	if len(s.Tools) != 0 || len(s.AllowedTools) != 0 || len(s.DisallowedTools) != 0 || s.Confined {
		t.Errorf("the session is confined inside its container: %+v", s)
	}
	if !slices.Equal(s.MCP["factory"], container.RelayCmd()) || len(s.MCP) != 1 {
		t.Errorf("MCP servers %v, want the relay to the door alone", s.MCP)
	}
	if s.Dir != container.RepoDir {
		t.Errorf("session in %q, want the container's clone", s.Dir)
	}
	// Claude Code's own subagents have the session's tools, the door's too.
	for _, want := range []string{"run commands", "network", "Only you file beads or set the brief", "not to use the factory MCP tools"} {
		if !strings.Contains(s.SystemPrompt, want) {
			t.Errorf("the session is not told of %q: %s", want, s.SystemPrompt)
		}
	}
	// Investigators report back: none of them files.
	if len(s.Subagents) == 0 {
		t.Error("no subagents to hand reading to")
	}
	for name, a := range s.Subagents {
		for _, tool := range door.Tools {
			if !slices.Contains(a.DisallowedTools, "mcp__factory__"+tool) {
				t.Errorf("subagent %s may call the door's %s", name, tool)
			}
		}
		if !strings.Contains(a.Prompt, "File nothing") {
			t.Errorf("subagent %s is not told to file nothing", name)
		}
	}
	if strings.Contains(s.SystemPrompt, "beads apply") {
		t.Error("the session is told of a command it cannot run")
	}
	// Codex takes no subagents of ours, and is told of none.
	codex := OwnerSession(r, "codex:gpt", "")
	if codex.Subagents != nil || strings.Contains(codex.SystemPrompt, "investigator") || !strings.Contains(codex.SystemPrompt, "Only you file beads") {
		t.Errorf("codex's session: %+v", codex)
	}
	if !slices.Equal(codex.MCP["factory"], container.RelayCmd()) {
		t.Errorf("codex's MCP servers %v, want the relay to the door", codex.MCP)
	}
}

// A planner is signed in to its own provider and every other the repo's
// config uses; a run of another kind to its own alone (TestSignIn).
func TestPlannerSignIns(t *testing.T) {
	r := NewRepo(t.TempDir(), &config.Repo{Models: config.Models{Plan: config.ModelList{"codex:p"}, Implement: config.ModelList{"claude:i"}}})
	if got := PlannerSignIns(r, "codex:p"); !slices.Equal(got, []string{"codex", "claude"}) {
		t.Errorf("sign-ins %q, want codex then claude", got)
	}
	w := &DockerWorkspace{ClaudeAuth: "claude-vol", AgyAuth: "agy-vol", CodexAuth: "codex-vol"}
	var c agent.Container
	for _, p := range PlannerSignIns(r, "codex:p") {
		w.signIn(&c, p)
	}
	if c.ClaudeAuth != "claude-vol" || c.CodexAuth != "codex-vol" || c.AgyAuth != "" {
		t.Errorf("planner's container %+v, want claude's and codex's sign-ins", c)
	}
}
