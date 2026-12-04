package dispatch

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/door"
)

// OwnerSession is the product owner the lead talks to in the terminal:
// plan-beads with prompt, model the provider's own id. Its shell runs in the
// sandbox (agent.Sandbox): it reads the repo and git's config, and nothing
// else, writes nothing and has no network. It reads beads and GitHub, and
// files beads into the Backlog, only through the door, the MCP server
// started as doorCmd for this repo, outside the sandbox. It also searches
// and reads the web, and asks the lead questions. Nothing it has selects,
// drops or answers a bead, or writes to git or GitHub.
func OwnerSession(dir, model, pluginDir, prompt string, doorCmd []string) agent.Spec {
	var allowed []string
	for _, t := range door.Tools {
		allowed = append(allowed, "mcp__factory__"+t)
	}
	return agent.Spec{Dir: dir, Model: model, PluginDir: pluginDir, Skill: "plan-beads", Prompt: prompt,
		Tools:        []string{"AskUserQuestion", "Read", "Grep", "Glob", "Bash", "WebSearch", "WebFetch"},
		AllowedTools: allowed,
		Sandbox:      &agent.Sandbox{Read: []string{"~/.gitconfig", "~/.config/git"}},
		MCP:          map[string][]string{"factory": doorCmd},
		SystemPrompt: "Read beads and GitHub, and file beads, with the factory MCP tools. Your shell reads this repository " +
			"and nothing else, writes nothing and has no network; that is by design, so do not look for a way round it.",
	}
}

// Door is the planner's door for repo r (door.Server); gh reads its GitHub.
func Door(r *Repo, gh door.GitHub) (*mcp.Server, error) {
	return door.Server(doorBacklog{r}, gh, PlanSchema)
}

// doorBacklog is a repo's beads as the door reads and files them.
type doorBacklog struct{ *Repo }

func (b doorBacklog) List(ctx context.Context, status, label string) ([]beads.Bead, error) {
	return b.BD.List(ctx, status, label)
}

func (b doorBacklog) Show(ctx context.Context, id string) (*beads.Bead, error) {
	return b.BD.Show(ctx, id)
}

func (b doorBacklog) Comments(ctx context.Context, id string) ([]beads.Note, error) {
	return b.BD.Comments(ctx, id)
}

// File checks the plan and files it, as the planning session.
func (b doorBacklog) File(ctx context.Context, plan []byte) (string, error) {
	p, err := CheckPlan(ctx, b.Repo, plan)
	if err != nil {
		return "", fmt.Errorf("the plan was rejected; nothing was written. Fix every error and file it again:\n%w", err)
	}
	return ApplyPlan(ctx, b.Repo, p, b.Cfg.Models.Plan.First(), "interactive")
}
