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
	}{
		{"headless", c.Args(ownerSpec("/repo", "opus", "/plugin", "/factory:plan-beads plan x"))},
		{"interactive", c.InteractiveArgs(OwnerSession("/repo", "opus", "/plugin", "/factory:plan-beads", "/home/plans/repo"))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			flags := map[string]string{}
			for i, a := range tt.argv[:len(tt.argv)-1] {
				if strings.HasPrefix(a, "--") {
					flags[a] = tt.argv[i+1]
				}
			}
			if flags["--permission-mode"] != "dontAsk" {
				t.Errorf("permission mode %q: an unlisted command would be asked, not refused", flags["--permission-mode"])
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
	// dontAsk refuses the AskUserQuestion dialog even when it is allowed, so
	// the session asks the lead in its reply.
	argv := (&agent.Claude{}).InteractiveArgs(s)
	if i := slices.Index(argv, "--tools"); i < 0 || slices.Contains(strings.Split(argv[i+1], ","), "AskUserQuestion") {
		t.Errorf("the session offers AskUserQuestion, which dontAsk refuses: %v", argv)
	}
	if !strings.Contains(s.SystemPrompt, "plain text") {
		t.Errorf("the session is not told to ask the lead in plain text: %q", s.SystemPrompt)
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
