package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpCmd struct {
	Repo  string `required:"" help:"The repo's path, fixed for the server's life."`
	Model string `required:"" help:"The pinned id of the session's model, recorded on what it files."`
}

// Run serves the door on stdin and stdout until the session ends. The repo
// and model come from the command line factory plan wrote, never from a
// tool call.
func (c mcpCmd) Run(ctx context.Context) error {
	r, err := repoAt(ctx, c.Repo)
	if err != nil {
		return err
	}
	s, err := dispatch.Door(r, c.Model, &github.Client{Dir: c.Repo})
	if err != nil {
		return err
	}
	return s.Run(ctx, &mcp.StdioTransport{})
}

type hookCmd struct {
	Pretool pretoolCmd `cmd:"" help:"Judge the tool call on stdin against the policy file named in FACTORY_POLICY; allow everything without one."`
}

type pretoolCmd struct{}

// Run always prints a reply and exits 0: the reply is the decision.
func (pretoolCmd) Run() error {
	return json.NewEncoder(os.Stdout).Encode(agent.PreToolUse(os.Getenv(agent.PolicyEnv), os.Stdin))
}

type beadsCmd struct {
	Apply applyCmd `cmd:"" help:"Check a plan (JSON) and file or change its beads in this repo."`
}

type applyCmd struct {
	File   string `arg:"" optional:"" help:"The plan, as JSON; - reads stdin."`
	Schema bool   `help:"Print the plan's JSON Schema and exit."`
}

// Run checks the whole plan against the repo's beads first, so a rejected
// plan writes nothing; the errors say what to fix. It files into the
// Backlog only: refinement queues ready beads, and one that names a risk
// waits for the lead's factory approve.
func (c applyCmd) Run(ctx context.Context) error {
	if c.Schema {
		fmt.Println(dispatch.PlanSchema)
		return nil
	}
	if c.File == "" {
		return fmt.Errorf("give the plan file, or - for stdin")
	}
	raw, err := readFileOrStdin(c.File)
	if err != nil {
		return err
	}
	r, err := cwdRepo(ctx)
	if err != nil {
		return err
	}
	p, err := dispatch.CheckPlan(ctx, r, raw)
	if err != nil {
		return fmt.Errorf("the plan was rejected; nothing was written. Fix every error and apply it again:\n%w", err)
	}
	table, err := dispatch.ApplyPlan(ctx, r, p, r.Config().Models.Plan.First(), "interactive")
	fmt.Print(table)
	return err
}

func readFileOrStdin(f string) ([]byte, error) {
	if f == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(f)
}
