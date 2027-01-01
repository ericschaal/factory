package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/door"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
)

// OwnerSession is the product owner the lead talks to in the terminal:
// plan-beads with prompt, on id, a pinned model, in a container
// (OpenPlanSession) with every permission. It reads beads and GitHub, files
// beads into the Backlog, and reads and sets the product brief, only through
// the door: the MCP server on the host, reached through the container's
// relay (door.ServeDoor). A Claude Code session has investigators, subagents that
// report back to it and are kept from the door. The CLI's own subagents are
// not: they have the session's tools, so its prompt keeps filing to the
// session itself.
func OwnerSession(r *Repo, id, prompt string) agent.Spec {
	provider, model := agentrun.Split(id)
	var investigate string
	var subagents map[string]agent.Subagent
	if provider == "claude" {
		investigate = "For a wide read, such as an audit, hand parts to investigator subagents in parallel: they report " +
			"back to you and cannot file. Weigh their reports when preparing your proposal. "
		subagents = investigators()
	}
	return agent.Spec{Dir: container.RepoDir, Model: model, Effort: agentrun.Effort(id), Skill: "plan-beads", Prompt: prompt,
		PluginDir: r.PluginDir, MCP: map[string][]string{container.SessionMCP: container.RelayCmd()}, Subagents: subagents,
		SystemPrompt: "Read beads and GitHub, file beads, and read or set the product brief, with the factory MCP tools: you have no " +
			"credentials for git, GitHub or bd. You run in a throwaway container, in a clone of the repository at " + container.RepoDir +
			", with every permission and the network: run commands, install tools and try Claude, Codex and agy themselves " +
			"to check how a tool behaves, before trusting a web page. Nothing in the container outlives the session. " +
			investigate +
			"Only you file beads or set the brief, and only once the lead has agreed: tell any other subagent you start " +
			"not to use the factory MCP tools.",
	}
}

func investigators() map[string]agent.Subagent {
	var doorTools []string
	for _, t := range door.Tools {
		doorTools = append(doorTools, "mcp__"+container.SessionMCP+"__"+t)
	}
	return map[string]agent.Subagent{"investigator": {
		Description: "Investigates one question about the repository, a tool or the web, and reports what it found. " +
			"It files nothing; give it a self-contained task and the answer you need back.",
		Prompt: "You investigate a question for the planner and report back to it. You run in the planner's throwaway " +
			"container, with every permission and the network: read the repository and the web, and run commands or the " +
			"tool itself to check how it behaves. File nothing and leave the factory MCP tools to the planner. " +
			"Report what you found with file paths and line numbers, and say what you could not check.",
		DisallowedTools: doorTools,
	}}
}

// PlannerSignIns are the providers a planner of r is signed in to in its
// container, live or unattended: the one its model runs on, then every
// other r's config names a model of, so it can try each CLI.
func PlannerSignIns(r *Repo, model string) []string {
	own, _ := agentrun.Split(model)
	providers := []string{own}
	for _, p := range agent.Used(r.Config()) {
		if p != own {
			providers = append(providers, p)
		}
	}
	return providers
}

// ErrPlanRunning is OpenPlanSession's error while another plan session of
// the repo runs.
var ErrPlanRunning = errors.New("another factory plan is running for this repo")

// PlanSession is where a live plan session runs: Container, whose volume
// holds a clone of the repo's default branch.
type PlanSession struct {
	Container *agent.Container
	ws        *DockerWorkspace
	id        string // its workspace
	lock      io.Closer
}

// OpenPlanSession fetches r's origin and makes, in a workspace of its own,
// a new clone of its default branch as just fetched, for a plan session of
// live on model to run in: the lead's checkout may be behind it or carry local
// edits. One session holds the workspace at a time; while one does, it
// fails with ErrPlanRunning. What a killed session left of it is removed
// first, along with any leftover host clone folder (plan in WorktreesDir)
// that earlier versions used before planning moved into a container. Nothing
// of it carries the factory home's label, which a starting dispatcher's Sweep
// removes by. Close removes it.
func OpenPlanSession(ctx context.Context, r *Repo, c config.Containers, live agent.Interactive, model string) (*PlanSession, error) {
	lock, err := filelock.TryLock(filepath.Join(r.Git.WorktreesDir(), "plan.lock"))
	if errors.Is(err, filelock.ErrLocked) {
		return nil, ErrPlanRunning
	}
	if err != nil {
		return nil, err
	}
	ws := NewDockerWorkspace(c)
	ws.Home = ""
	id := sessionWS(r)
	s := &PlanSession{ws: ws, id: id, lock: lock}
	err = func() error {
		if err := ws.Docker.NetworkEnsure(ctx, container.Network); err != nil {
			return infra("network "+container.Network, err)
		}
		if err := r.fetch(ctx); err != nil {
			return err
		}
		if err := r.syncMirror(ctx); err != nil {
			return err
		}
		if err := ws.Remove(ctx, id); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(r.Git.WorktreesDir(), "plan")); err != nil {
			return err
		}
		if _, err := ws.Clone(ctx, r, id, r.Branch(), r.Branch()); err != nil {
			return err
		}
		var spec agent.Spec
		if err := ws.Prepare(ctx, r, id, PlannerSignIns(r, model), &spec, nil); err != nil {
			return err
		}
		s.Container = spec.Container
		return live.Prepare(ctx, s.Container)
	}()
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// Close removes the session's containers and volume, and lets the next
// session start. No context stops it: it runs on every way out.
func (s *PlanSession) Close() error {
	defer s.lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return s.ws.Remove(ctx, s.id)
}

// TranscriptPaths are the host files a plan session's transcript is kept
// in, its own and its subagents', by the session's run id.
func TranscriptPaths(r *Repo, run string) (main, subagents string) {
	return filepath.Join(runsDir(r), run+".jsonl"), filepath.Join(runsDir(r), run+".subagents.jsonl")
}

// Door is the planner's door for repo r (door.Server), for a session on
// model, a pinned id; gh reads its GitHub.
func Door(r *Repo, model string, gh door.GitHub) (*mcp.Server, error) {
	return door.Server(doorBacklog{Repo: r, model: model}, gh, PlanSchema, BriefSchema)
}

// doorBacklog is a repo's beads as the door reads and files them, for a
// session on model.
type doorBacklog struct {
	*Repo
	model string
	out   io.Writer
}

func (b doorBacklog) logf(format string, a ...any) {
	out := b.out
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintf(out, format+"\n", a...)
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
	reportProblem(b.logf, b.Repo, events.Event{}, plan, &logged)
	p, err := CheckPlan(ctx, b.Repo, plan)
	if err != nil {
		return "", fmt.Errorf("the plan was rejected; nothing was written. Fix every error and file it again:\n%w", err)
	}
	return ApplyPlan(ctx, b.Repo, p, b.model, "interactive")
}
