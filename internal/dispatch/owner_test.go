package dispatch

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
)

// The product owner can file beads but never write code, whichever way it is
// started: the claude command line is where that is enforced.
func TestOwnerIsConfined(t *testing.T) {
	c := &agent.Claude{}
	for _, tt := range []struct {
		name string
		argv []string
		mode string // dontAsk refuses; the interactive session refuses with its --settings hook
	}{
		{"headless", c.Args(ownerSpec("/repo", "opus", "/plugin", "/factory:plan-beads plan x")), "dontAsk"},
		{"interactive", c.InteractiveArgs(OwnerSession("/repo", "opus", "/plugin", "/factory:plan-beads", "/home/plans/repo")), "default"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			flags := map[string]string{}
			for i, a := range tt.argv[:len(tt.argv)-1] {
				if strings.HasPrefix(a, "--") {
					flags[a] = tt.argv[i+1]
				}
			}
			if flags["--permission-mode"] != tt.mode {
				t.Errorf("permission mode %q, want %q", flags["--permission-mode"], tt.mode)
			}
			if _, ok := flags["--settings"]; ok != (tt.mode == "default") {
				t.Errorf("--settings %t in %s mode: an unlisted command would be asked, not refused", ok, tt.mode)
			}
			if _, ok := flags["--strict-mcp-config"]; !ok {
				t.Error("MCP servers are loaded")
			}
			for _, tool := range strings.Split(flags["--tools"], ",") {
				if tool == "Edit" || tool == "NotebookEdit" || tool == "Agent" || tool == "Task" {
					t.Errorf("has %s", tool)
				}
			}
			for _, rule := range strings.Split(flags["--allowedTools"], ",") {
				if rule == "Bash" || rule == "Edit" || rule == "Write" || strings.HasPrefix(rule, "Bash(git commit") ||
					strings.HasPrefix(rule, "Bash(git worktree") || strings.HasPrefix(rule, "Bash(bd create") {
					t.Errorf("allows %s", rule)
				}
			}
			if !strings.Contains(flags["--disallowedTools"], "Bash(bd comments add:*)") {
				t.Errorf("bd comments add is allowed by the bd comments prefix")
			}
		})
	}
}

func TestOwnerSessionWritesOnlyPlans(t *testing.T) {
	s := OwnerSession("/repo", "opus", "/plugin", "/factory:plan-beads", "/home/plans/repo")
	if !slices.Contains(s.Tools, "AskUserQuestion") {
		t.Errorf("the session cannot ask the lead: %v", s.Tools)
	}
	if !slices.Contains(s.AllowedTools, "Edit(//home/plans/repo/**)") {
		t.Errorf("plan directory rule: %v", s.AllowedTools)
	}
	if !strings.Contains(s.SystemPrompt, "/home/plans/repo") {
		t.Errorf("the session is not told where to write: %q", s.SystemPrompt)
	}
	if slices.Contains(ownerSpec("/repo", "opus", "/plugin", "x").AllowedTools, "Bash(factory beads apply:*)") {
		t.Error("a headless owner can apply its own plan; the dispatcher applies it")
	}
}
