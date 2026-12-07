package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/plugin"
)

type planCmd struct {
	Goal []string `arg:"" optional:"" passthrough:"" help:"What to plan; omit to start an open conversation."`
}

func (c planCmd) Run(ctx context.Context) error {
	return plan(ctx, strings.TrimSpace(strings.Join(c.Goal, " ")))
}

type refineCmd struct {
	Repo string `arg:"" optional:"" help:"Registered repo name; default: the repo you are in."`
}

func (c refineCmd) Run(ctx context.Context) error {
	_, repos, err := load(ctx, false)
	if err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	for _, r := range repos {
		if c.Repo == r.Name || c.Repo == "" && contains(r, wd) {
			msg, err := dispatch.RequestRefine(config.DefaultControl(), r)
			if err == nil {
				fmt.Println(msg)
			}
			return err
		}
	}
	return fmt.Errorf("no registered repo %q; run it inside one or name it", c.Repo)
}

// plan opens an interactive product owner in the current repo: plan-beads
// with the repo's plan model, in the sandbox, with the door to this repo's
// beads and GitHub (dispatch.OwnerSession).
// With no goal the skill asks what to plan. The provider's interactive
// session runs as a child with the terminal and files beads into the
// Backlog; when it ends, the ready beads waiting for the lead are listed.
func plan(ctx context.Context, goal string) error {
	repo, cfg, err := cwdRepo(ctx)
	if err != nil {
		return err
	}
	r := dispatch.NewRepo(repo, cfg)
	// Its own copy: rewriting the dispatcher's while it runs would pull the
	// skills out from under a live run.
	dir, err := plugin.Materialize(filepath.Base(repo)+"-plan", repo)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := planSession(ctx, r, agent.Backends(), dir, self, goal, runOwner); err != nil {
		return err
	}
	ready, err := dispatch.ReadyBeads(ctx, r)
	fmt.Print(ready)
	return err
}

// planSession runs the planner on the terminal with run, in a clone of
// origin's default branch made for it (dispatch.PlanClone) and removed when
// it ends; its door, self's MCP server, reads and files r's beads.
func planSession(ctx context.Context, r *dispatch.Repo, backends map[string]agent.Backend, pluginDir, self, goal string,
	run func(*exec.Cmd) (bool, error)) error {
	clone, remove, err := dispatch.PlanClone(ctx, r)
	if err != nil {
		return fmt.Errorf("cloning origin's %s for the planner: %w", r.Cfg.Repo.DefaultBranch, err)
	}
	defer func() {
		if err := remove(); err != nil {
			fmt.Fprintf(os.Stderr, "factory: removing the planner's clone %s: %v\n", clone, err)
		}
	}()
	id := r.Cfg.Models.Plan.First()
	door := []string{self, "mcp", "--repo", r.Path}
	cmd, err := ownerCommand(backends, id, func(model string) agent.Spec {
		return dispatch.OwnerSession(clone, model, pluginDir, planPrompt(goal), door)
	})
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	terminated, err := run(cmd)
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return fmt.Errorf("the %s session did not run: %w", id, err)
	}
	if terminated {
		return errors.New("stopped by SIGTERM")
	}
	return nil
}

// runOwner runs the interactive child and waits for it. The child
// stays in factory's process group, the terminal's foreground one, so it can
// read the terminal and gets Ctrl-C from it: factory catches Ctrl-C too, so
// it does not end factory, and handles it (not ignores it), so the child still
// gets it. A SIGTERM sent to factory alone is passed on to the child, which
// would otherwise outlive it. It reports whether factory got one.
func runOwner(cmd *exec.Cmd) (terminated bool, err error) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		return false, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case s := <-sigs:
			if s == syscall.SIGTERM {
				terminated = true
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
		case err := <-done:
			return terminated, err
		}
	}
}

// ownerCommand is the interactive session for models.plan, the pinned id id,
// from its provider's backend, with s the session for the provider's own
// model id.
func ownerCommand(backends map[string]agent.Backend, id string, s func(model string) agent.Spec) (*exec.Cmd, error) {
	provider, model := agentrun.Split(id)
	be, ok := backends[provider]
	if !ok {
		return nil, fmt.Errorf("models.plan is %q, and this build has no %q provider", id, provider)
	}
	cmd, err := be.Interactive(s(model))
	if errors.Is(err, errors.ErrUnsupported) {
		return nil, fmt.Errorf("models.plan is %q, and %s has no interactive session for factory plan; set models.plan to a model of a provider that has one", id, provider)
	}
	return cmd, err
}

// planPrompt is plan-beads' arguments: plan the goal, or no mode so it asks
// for one.
func planPrompt(goal string) string {
	if goal == "" {
		return ""
	}
	return "plan " + goal
}
