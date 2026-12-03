package dispatch

import (
	"path/filepath"

	"github.com/ericschaal/factory/internal/agent"
)

// The product owner plans: it reads the code, bd and GitHub, and files beads
// through a checked plan. Its runs are confined to that, so no request can
// turn it into an implementer: it has no tool that edits, no MCP server, and
// any command not listed here is refused rather than asked.
var (
	ownerTools = []string{"Read", "Grep", "Glob", "Bash"}
	ownerReads = []string{"Read", "Grep", "Glob",
		"Bash(bd show:*)", "Bash(bd list:*)", "Bash(bd ready:*)", "Bash(bd comments:*)",
		"Bash(git log:*)", "Bash(git show:*)", "Bash(git diff:*)", "Bash(git status:*)",
		"Bash(git grep:*)", "Bash(git ls-files:*)", "Bash(git blame:*)", "Bash(git rev-parse:*)",
		"Bash(gh pr list:*)", "Bash(gh pr view:*)", "Bash(gh pr diff:*)",
		"Bash(factory beads apply --schema)"}
	// ownerWrites are subcommands under a prefix ownerReads allows.
	ownerWrites = []string{"Bash(bd comments add:*)"}
)

// ownerSpec is a headless product owner: plan-beads with the arguments in
// prompt. It returns its plan as its result, and the dispatcher applies it.
func ownerSpec(dir, pluginDir, prompt string) agent.Spec {
	return agent.Spec{Dir: dir, PluginDir: pluginDir, Skill: "plan-beads", Prompt: prompt,
		Confined: true, Tools: ownerTools, AllowedTools: ownerReads, DisallowedTools: ownerWrites}
}

// OwnerSession is the product owner the lead talks to in the terminal. It
// also asks the lead questions, writes its plans in planDir and files them
// with factory beads apply. model is the provider's own id.
func OwnerSession(dir, model, pluginDir, prompt, planDir string) agent.Spec {
	s := ownerSpec(dir, pluginDir, prompt)
	s.Model = model
	s.Tools = append([]string{"AskUserQuestion", "Write"}, ownerTools...)
	// "//" makes the path absolute in a permission rule.
	s.AllowedTools = append([]string{"Edit(/" + filepath.Join(planDir, "**") + ")", "Bash(factory beads apply:*)"}, ownerReads...)
	s.SystemPrompt = "Save each plan with the Write tool in " + planDir + ", the only place you can write, " +
		"then run factory beads apply on it as a command of its own."
	return s
}
