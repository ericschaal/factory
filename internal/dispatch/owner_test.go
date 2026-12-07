package dispatch

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/door"
)

// The product owner writes no code and touches no git, bd or GitHub but
// through the door: it has no edit tool, its shell is sandboxed to reading
// the repo, and the only tools it may use without asking are the door's.
func TestOwnerSession(t *testing.T) {
	s := OwnerSession("/repo", "opus", "/plugin", "", []string{"/bin/factory", "mcp", "--repo", "/repo"})
	for _, tool := range s.Tools {
		if tool == "Edit" || tool == "Write" || tool == "NotebookEdit" || tool == "Agent" || tool == "Task" {
			t.Errorf("has %s", tool)
		}
	}
	if !slices.Contains(s.Tools, "AskUserQuestion") || !slices.Contains(s.Tools, "WebFetch") {
		t.Errorf("tools %v: it asks the lead and reads the web", s.Tools)
	}
	if s.Sandbox == nil || slices.ContainsFunc(s.Sandbox.Read, func(p string) bool { return p == "~/" || p == "~" }) {
		t.Errorf("sandbox %+v: the shell must not read the home directory", s.Sandbox)
	}
	if !slices.Equal(s.MCP["factory"], []string{"/bin/factory", "mcp", "--repo", "/repo"}) || len(s.MCP) != 1 {
		t.Errorf("MCP servers %v, want the door alone", s.MCP)
	}
	var want []string
	for _, tool := range door.Tools {
		want = append(want, "mcp__factory__"+tool)
	}
	if !slices.Equal(s.AllowedTools, want) {
		t.Errorf("allowed %v, want the door's tools alone", s.AllowedTools)
	}
	// Investigators read for it and report back: none of them files, asks
	// the lead or starts a subagent of its own.
	if len(s.Subagents) == 0 {
		t.Error("no subagents to hand reading to")
	}
	for name, a := range s.Subagents {
		if len(a.Tools) == 0 {
			t.Errorf("subagent %s has no tools, so Claude Code would give it every one", name)
		}
		for _, tool := range a.Tools {
			if !slices.Contains(s.Tools, tool) || tool == "AskUserQuestion" || strings.HasPrefix(tool, "mcp__") {
				t.Errorf("subagent %s has %s", name, tool)
			}
		}
	}
	if strings.Contains(s.SystemPrompt, "beads apply") {
		t.Error("the session is told of a command it cannot run")
	}
}
