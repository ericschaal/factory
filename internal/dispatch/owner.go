package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/door"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
)

// OwnerSession is the product owner the lead talks to in the terminal:
// plan-beads with prompt, model the provider's own id. Its shell runs in the
// sandbox (agent.Sandbox): it reads the repo and git's config, and nothing
// else, writes nothing and has no network. It reads beads and GitHub, files
// beads into the Backlog, and reads and sets the product brief, only through
// the door, the MCP server
// started as doorCmd for this repo, outside the sandbox. It also searches
// and reads the web, and asks the lead questions. It may hand reading to
// investigators, subagents that report back to it: they have its tools but
// the door and AskUserQuestion, so only it files. Nothing it has queues,
// drops or answers a bead, or writes to git or GitHub.
func OwnerSession(dir, model, pluginDir, prompt string, doorCmd []string) agent.Spec {
	var allowed []string
	for _, t := range door.Tools {
		allowed = append(allowed, "mcp__factory__"+t)
	}
	read := []string{"Read", "Grep", "Glob", "Bash", "WebSearch", "WebFetch"}
	return agent.Spec{Dir: dir, Model: model, PluginDir: pluginDir, Skill: "plan-beads", Prompt: prompt,
		Tools:        append([]string{"AskUserQuestion"}, read...),
		AllowedTools: allowed,
		Sandbox:      &agent.Sandbox{Read: []string{"~/.gitconfig", "~/.config/git"}},
		MCP:          map[string][]string{"factory": doorCmd},
		SystemPrompt: "Read beads and GitHub, file beads, and read or set the product brief, with the factory MCP tools. Your shell reads this repository " +
			"and nothing else, writes nothing and has no network; that is by design, so do not look for a way round it. " +
			"For a wide read, such as an audit, hand parts to investigator subagents in parallel: they read and report " +
			"back to you and cannot file. Weigh their reports when preparing your proposal.",
		Subagents: map[string]agent.Subagent{"investigator": {
			Description: "Investigates one question about the repository or the web, read-only, and reports what it found. " +
				"It files nothing; give it a self-contained task and the answer you need back.",
			Prompt: "You investigate a question for the planner and report back to it. Read the repository and the web; " +
				"your shell reads this repository and nothing else, writes nothing and has no network, by design. " +
				"Report what you found with file paths and line numbers, and say what you could not check.",
			Tools: read,
		}},
	}
}

// ErrPlanRunning is PlanClone's error while another plan session of the repo
// holds its clone.
var ErrPlanRunning = errors.New("another factory plan is running for this repo")

// PlanClone fetches r's origin and makes a new clone of its default branch,
// as just fetched, for a plan session to read: the lead's checkout may be
// behind it or carry local edits. It is in the repo's throwaway clones
// (gitx.Repo.WorktreesDir), apart from the workspaces of the dispatcher's
// runs, and always at the same path: Claude Code asks the lead to trust each
// new folder it starts in, so a fixed one is asked about once, not on every
// session. One session holds it at a time; while one does, PlanClone fails
// with ErrPlanRunning. remove removes it and lets the next session have it.
func PlanClone(ctx context.Context, r *Repo) (dir string, remove func() error, err error) {
	dir = filepath.Join(r.Git.WorktreesDir(), "plan")
	lock, err := filelock.TryLock(dir + ".lock")
	if errors.Is(err, filelock.ErrLocked) {
		return "", nil, ErrPlanRunning
	}
	if err != nil {
		return "", nil, err
	}
	remove = func() error {
		defer lock.Close()
		return os.RemoveAll(dir)
	}
	if err := r.fetch(ctx); err != nil {
		_ = remove()
		return "", nil, err
	}
	if err := r.Git.CheckoutDetached(ctx, dir, "origin/"+r.Branch()); err != nil {
		_ = remove()
		return "", nil, err
	}
	return dir, remove, nil
}

// Door is the planner's door for repo r (door.Server), for a session on
// model, a pinned id; gh reads its GitHub.
func Door(r *Repo, model string, gh door.GitHub) (*mcp.Server, error) {
	return door.Server(doorBacklog{r, model}, gh, PlanSchema, BriefSchema)
}

// doorBacklog is a repo's beads as the door reads and files them, for a
// session on model.
type doorBacklog struct {
	*Repo
	model string
}

func (b doorBacklog) List(ctx context.Context, status, label string) ([]beads.Bead, error) {
	return b.BD.List(ctx, status, label)
}

func (b doorBacklog) Show(ctx context.Context, id string) (*beads.Bead, error) {
	return b.BD.Show(ctx, id)
}

func (b doorBacklog) Comments(ctx context.Context, id string) ([]beads.Note, error) {
	return b.BD.Comments(ctx, id)
}

func (b doorBacklog) Brief(ctx context.Context) ([]byte, error) {
	br, err := LoadBrief(ctx, b.Repo)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(br, "", "  ")
}

func (b doorBacklog) SetBrief(ctx context.Context, brief []byte) (string, error) {
	return SaveBrief(ctx, b.Repo, brief)
}

// File checks the plan and files it, as the planning session.
func (b doorBacklog) File(ctx context.Context, plan []byte) (string, error) {
	var logged string
	reportProblem(b.Repo, events.Event{}, plan, &logged)
	p, err := CheckPlan(ctx, b.Repo, plan)
	if err != nil {
		return "", fmt.Errorf("the plan was rejected; nothing was written. Fix every error and file it again:\n%w", err)
	}
	return ApplyPlan(ctx, b.Repo, p, b.model, "interactive")
}
