package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/door"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/plugin"
)

type refineCmd struct {
	Repo string `arg:"" optional:"" help:"Registered repo name; default: the repo you are in."`
}

func (c refineCmd) Run() error {
	r, err := namedRepo(c.Repo)
	if err != nil {
		return err
	}
	msg, err := dispatch.RequestRefine(config.DefaultControl(), r)
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

type auditCmd struct {
	Repo string `arg:"" optional:"" help:"Registered repo name; default: the repo you are in."`
}

func (c auditCmd) Run(ctx context.Context) error {
	r, err := namedRepo(c.Repo)
	if err != nil {
		return err
	}
	msg, err := dispatch.RequestAudit(ctx, config.DefaultControl(), r)
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

type planCmd struct {
	Model *string  `help:"Use provider:model[@effort] instead of the first model in models.plan. Put --model before the goal. Flags after the first word are part of the goal."`
	Goal  []string `arg:"" optional:"" passthrough:"" help:"What to plan; omit to start an open conversation."`
}

func (c planCmd) Run(ctx context.Context) error {
	r, err := cwdRepo(ctx)
	if err != nil {
		return err
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	r.Mirror = filepath.Join(g.Containers.Mirrors, r.Name)
	// Its own copy: rewriting the dispatcher's while it runs would pull the
	// skills out from under a live run.
	if r.PluginDir, err = plugin.Materialize(r.Name+"-plan", r.Path); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := c.planSession(ctx, r, g.Containers, agent.Backends(), config.DefaultControl(), self, isTerminal(os.Stdin), dockerReady); err != nil {
		return err
	}
	ready, err := dispatch.ReadyBeads(ctx, r)
	fmt.Print(ready)
	return err
}

// dockerReady pins the docker context and makes the runtime check
// `factory run` makes.
func dockerReady(ctx context.Context) error {
	if _, err := container.PinContext(ctx, container.Docker{}); err != nil {
		return fmt.Errorf("docker is not working, and the planner runs in a container: see `factory doctor`: %w", err)
	}
	if !container.Doctor(ctx, container.Docker{}, runtime.GOOS, os.Stderr) {
		return errors.New("docker can't run the planner safely here: fix what `factory doctor` failed")
	}
	return nil
}

// planSession runs the planner on standard input, a terminal when tty, in a
// container (dispatch.OpenPlanSession) removed when it ends; its door,
// self's MCP server on the host, reads and files r's beads. It keeps in
// control the usage limit the session ends at. It starts no session on a
// model at a limit there, on a provider that needs a terminal without one,
// or unless ready passes.
func (c planCmd) planSession(ctx context.Context, r *dispatch.Repo, containers config.Containers, backends map[string]agent.Backend,
	control config.ControlFile, self string, tty bool, ready func(context.Context) error) error {
	live := make(map[string]bool, len(backends))
	for provider, backend := range backends {
		_, live[provider] = backend.(agent.Interactive)
	}
	// An unreadable control state is no reason to block a conversation.
	ctrl, err := control.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "factory: control state: %v\n", err)
		ctrl = &config.Control{}
	}
	id, err := pipeline.PlanModel(r.Config().Models.Plan, c.Model, pipeline.InForce(ctrl.Limits, time.Now()), live)
	if err != nil {
		return err
	}
	provider, _ := agentrun.Split(id)
	backend := backends[provider].(agent.Interactive)
	if !tty && backend.NeedsTerminal() {
		return fmt.Errorf("a live %s session needs a terminal, and standard input is not one: run factory plan in a terminal, with the goal on its command line", provider)
	}
	// From here on a SIGTERM, or the SIGHUP of a closed terminal, stops the
	// session and still cleans up after it: neither may end the process.
	stopped, release := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGHUP)
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(stopped, cancel)()
	if err := ready(ctx); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "Starting the planner's container.")
	place, err := dispatch.OpenPlanSession(ctx, r, containers, backend, id)
	if err != nil {
		return fmt.Errorf("readying the planner's container with origin's %s: %w", r.Branch(), err)
	}
	defer func() {
		if err := place.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "factory: removing the planner's container and volume:", err)
		}
	}()
	session := agent.NewSessionID()
	goal := strings.TrimSpace(strings.Join(c.Goal, " "))
	spec := dispatch.OwnerSession(r, id, planPrompt(goal))
	spec.SessionID = session
	spec.Container = place.Container
	name := container.AgentName(place.Container.RunID)
	cmd, err := backend.Interactive(spec, name, tty)
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	run := "plan-" + session
	ev := events.Event{Event: events.PlanStarted, Run: run, Model: id}
	if err := r.Log.Add(ev); err != nil {
		fmt.Fprintln(os.Stderr, "factory: recording planning start:", err)
	}
	fmt.Fprintln(os.Stderr, "Planning with", id)
	terminated, err := runOwner(stopped, cmd, name, []string{self, "mcp", "--repo", r.Path, "--model", id})
	ev.Event = events.PlanEnded
	if terminated || err != nil {
		ev.Detail = "stopped"
	}
	main, subagents := dispatch.TranscriptPaths(r, run)
	if saveErr := backend.End(place.Container, main, subagents); saveErr != nil {
		fmt.Fprintln(os.Stderr, "factory: keeping what the session left:", saveErr)
	}
	res, readErr := backend.ReadSession(main, subagents)
	if readErr != nil {
		fmt.Fprintln(os.Stderr, "factory: reading what the session used:", readErr)
	}
	if limitErr := dispatch.RecordSessionLimit(control, r, id, res, time.Now()); limitErr != nil {
		fmt.Fprintln(os.Stderr, "factory: recording the session's usage limit:", limitErr)
	}
	ev.Measure(id, res)
	if logErr := r.Log.Add(ev); logErr != nil {
		fmt.Fprintln(os.Stderr, "factory: recording planning end:", logErr)
	}
	if terminated {
		return errors.New("stopped by a signal")
	}
	// An exit code of -1 is the docker CLI killed by a signal: not the
	// session's own exit either, and a SIGHUP sent to the whole process
	// group can end the CLI before it is seen here.
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() >= 0 && !dockerFailed(exit.ExitCode()) {
		return nil // the session's own exit
	}
	if err != nil {
		return fmt.Errorf("the %s session did not run to its end: %w", id, err)
	}
	return nil
}

// dockerFailed reports whether docker run's exit code is docker's own
// failure, or a command it could not run, not the session's (notSignedIn).
func dockerFailed(code int) bool { return code >= 125 && code <= 127 }

// stopDeadline is how long a stopped session's docker CLI gets to end once
// its container is being removed, before it is killed.
const stopDeadline = 30 * time.Second

// runOwner runs the session's docker command, for the container name, with
// doorCmd, its tools' server, on the host (door.ServeDoor), and waits for
// it. On a terminal Ctrl-C is a key the session reads; factory catches the
// signal too, so one sent to its process group does not end it before it
// has cleaned up. When stopped ends, a SIGTERM or SIGHUP sent to factory,
// the session ends, and runOwner reports it; one that was stopped already
// does not start. Signalling the docker CLI does not reliably end the
// container, so on every way out the container is removed by name, and then
// the door's processes are stopped. A stopped session's container may not
// exist yet, so it is removed again until the docker CLI ends, which is
// killed at stopDeadline.
func runOwner(stopped context.Context, cmd *exec.Cmd, name string, doorCmd []string) (terminated bool, err error) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt)
	defer signal.Stop(sigs)
	if stopped.Err() != nil {
		return true, nil
	}
	if err := cmd.Start(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- door.ServeDoor(ctx, name, doorCmd) }()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	remove := func() {
		if err := removeContainer(name); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such container") {
			fmt.Fprintf(os.Stderr, "factory: removing the planner's container %s: %v\n", name, err)
		}
	}
	defer func() {
		remove()
		cancel()
		if err := <-served; err != nil {
			fmt.Fprintln(os.Stderr, "factory: the planner's factory tools:", err)
		}
	}()
	select {
	case err := <-done:
		return stopped.Err() != nil, err
	case <-stopped.Done():
	}
	deadline := time.After(stopDeadline)
	again := time.NewTicker(500 * time.Millisecond)
	defer again.Stop()
	for {
		remove()
		select {
		case err := <-done:
			return true, err
		case <-deadline:
			_ = cmd.Process.Kill()
			return true, <-done
		case <-again.C:
		}
	}
}

// planPrompt is plan-beads' arguments: plan the goal, or no mode so it asks
// for one.
func planPrompt(goal string) string {
	if goal == "" {
		return ""
	}
	return "plan " + goal
}
