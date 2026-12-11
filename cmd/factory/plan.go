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
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/pipeline"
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

func (c refineCmd) Run() error {
	_, repos, err := load(false)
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

type auditCmd struct {
	Repo string `arg:"" optional:"" help:"Registered repo name; default: the repo you are in."`
}

func (c auditCmd) Run(ctx context.Context) error {
	_, repos, err := load(false)
	if err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	for _, r := range repos {
		if c.Repo == r.Name || c.Repo == "" && contains(r, wd) {
			msg, err := dispatch.RequestAudit(ctx, config.DefaultControl(), r)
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
	r, err := cwdRepo(ctx)
	if err != nil {
		return err
	}
	repo := r.Path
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
	// The limits only steer the choice of model: an unreadable control
	// state is no reason not to plan.
	ctrl, err := config.LoadControl()
	if err != nil {
		fmt.Fprintf(os.Stderr, "factory: control state: %v\n", err)
		ctrl = &config.Control{}
	}
	paused := pipeline.InForce(ctrl.Limits, time.Now())
	if err := planSession(ctx, r, agent.Backends(), paused, dir, self, goal, runOwner); err != nil {
		return err
	}
	ready, err := dispatch.ReadyBeads(ctx, r)
	fmt.Print(ready)
	return err
}

// planSession runs the planner on the terminal with run, in a clone of
// origin's default branch made for it (dispatch.PlanClone) and removed when
// it ends; its door, self's MCP server, reads and files r's beads.
func planSession(ctx context.Context, r *dispatch.Repo, backends map[string]agent.Backend, paused map[string]config.Limit, pluginDir, self, goal string,
	run func(*exec.Cmd) (bool, error)) error {
	clone, remove, err := dispatch.PlanClone(ctx, r)
	if err != nil {
		return fmt.Errorf("cloning origin's %s for the planner: %w", r.Branch(), err)
	}
	defer func() {
		if err := remove(); err != nil {
			fmt.Fprintf(os.Stderr, "factory: removing the planner's clone %s: %v\n", clone, err)
		}
	}()
	cmd, id, err := ownerCommand(backends, r.Config().Models.Plan, paused, func(id, model string) agent.Spec {
		door := []string{self, "mcp", "--repo", r.Path, "--model", id}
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

// ownerCommand is the interactive session on the first model of list, the
// pinned ids of models.plan, that no limit in paused stops and whose
// provider has one, with s the session for the pinned id and the provider's
// own model id. It returns the pinned id it picked.
func ownerCommand(backends map[string]agent.Backend, list []string, paused map[string]config.Limit, s func(id, model string) agent.Spec) (*exec.Cmd, string, error) {
	var skipped []string
	for _, id := range list {
		if scope := pipeline.PausedBy(paused, id); scope != "" {
			skipped = append(skipped, fmt.Sprintf("%s is at the %s usage limit", id, scope))
			continue
		}
		provider, model := agentrun.Split(id)
		be, ok := backends[provider]
		if !ok {
			skipped = append(skipped, fmt.Sprintf("this build has no %q provider for %s", provider, id))
			continue
		}
		cmd, err := be.Interactive(s(id, model))
		if errors.Is(err, errors.ErrUnsupported) {
			skipped = append(skipped, provider+" has no interactive session")
			continue
		}
		return cmd, id, err
	}
	return nil, "", fmt.Errorf("models.plan has no model factory plan can start now: %s", strings.Join(skipped, "; "))
}

// planPrompt is plan-beads' arguments: plan the goal, or no mode so it asks
// for one.
func planPrompt(goal string) string {
	if goal == "" {
		return ""
	}
	return "plan " + goal
}
