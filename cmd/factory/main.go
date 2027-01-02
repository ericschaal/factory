// Command factory runs the dispatcher and its controls.
//
//	factory init              onboard the current repo
//	factory prepare [path]    build the checked-out commit's development images
//	factory run               run the dispatcher in the foreground
//	factory status            live runs, the merge line, what waits on you
//	factory log [-f] [--bead id] [--event name] [-n N]
//	factory pause | resume    stop or restart new runs
//	factory answer <id> "…"   answer an escalation and put the bead back to work
//	factory drop <id>         ask the dispatcher to drop a bead (Deny, on a risk)
//	factory plan [goal]       talk with the product owner in this repo; it files beads into the Backlog
//	factory approve <id>...   approve the risks shaped beads name; each joins the queue on its turn
//	factory queue <id>...     Queue it: put ready beads in the queue now; others in Later join once shaped
//	factory later <id>        Not now: a bead waits in Later until you queue it
//	factory goal done|not-yet <id>  answer whether a goal with no open work for a week is done
//	factory board             serve the board on this machine: every bead by state; act on one from it
//	factory refine [repo]     a backlog refinement round now
//	factory audit [repo]      a code audit now, without waiting for 50 merges
//	factory beads apply FILE  file or change the product owner's beads (--schema: the plan's schema)
//	factory doctor            check workspace isolation, project images and provider sign-ins
//	factory login claude|agy|codex  sign a provider's CLI in for agent runs (--status: only check)
//	factory hook pretool      judge an agent's tool call against its run's policy (agy runs it)
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/alecthomas/kong"
)

// cli is the command line: one struct per command, each with its own --help.
type cli struct {
	Init    initCmd    `cmd:"" help:"Onboard the current repo."`
	Prepare prepareCmd `cmd:"" help:"Prepare the current commit's tools for Docker and any requested Tart image."`
	Run     runCmd     `cmd:"" help:"Run the dispatcher in the foreground."`
	Status  statusCmd  `cmd:"" help:"Live runs, the merge line, what waits on you."`
	Log     logCmd     `cmd:"" help:"The event log of every registered repo."`
	Usage   usageCmd   `cmd:"" help:"Token usage, API-equivalent costs and delivery outcomes."`
	Pause   pauseCmd   `cmd:"" help:"Stop new runs (running agents finish)."`
	Resume  resumeCmd  `cmd:"" help:"Restart new runs."`
	Answer  answerCmd  `cmd:"" help:"Answer an escalation; the bead goes back to work."`
	Drop    dropCmd    `cmd:"" help:"Ask the dispatcher to drop a bead."`
	Plan    planCmd    `cmd:"" help:"Talk with the product owner (plan-beads) in this repo; it files beads into the Backlog."`
	Approve approveCmd `cmd:"" help:"Approve the risks shaped beads name; each then joins the queue on its turn."`
	Queue   queueCmd   `cmd:"" help:"Queue it: put ready beads in the queue now, past their turn, allowing the risks they name; one in Later not shaped yet joins once refinement shapes it."`
	Later   laterCmd   `cmd:"" help:"Not now: a bead waits in Later until you queue it or send it to the planner."`
	Goal    goalCmd    `cmd:"" help:"Answer whether a goal whose work has all closed, none for a week, is done."`
	Board   boardCmd   `cmd:"" help:"Serve the board on this machine until you stop it: every bead by state, live; act on one from it."`
	Refine  refineCmd  `cmd:"" help:"Ask for a backlog refinement round now."`
	Audit   auditCmd   `cmd:"" help:"Ask for a code audit now, without waiting for 50 merges; it still waits for the last audit's open beads."`
	Beads   beadsCmd   `cmd:"" help:"The product owner's door to bd."`
	Doctor  doctorCmd  `cmd:"" help:"Check workspace isolation, project images and provider sign-ins."`
	Login   loginCmd   `cmd:"" help:"Sign a provider's CLI in for agent runs: claude, agy or codex. Ctrl-C cancels."`
	Hook    hookCmd    `cmd:"" hidden:"" help:"Hooks the agent CLIs run."`
	MCP     mcpCmd     `cmd:"" name:"mcp" hidden:"" help:"The planner's door to one repo's beads and GitHub, as an MCP server on stdio."`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var c cli
	k := newParser(ctx, &c)
	kc, err := parse(k, os.Args[1:])
	exitOnParseError(k, err)
	if err := kc.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "factory:", err)
		os.Exit(1) //nolint:gocritic // stop only unregisters the signal handler, and the process is exiting
	}
}

func newParser(ctx context.Context, c *cli, opts ...kong.Option) *kong.Kong {
	return kong.Must(c, append([]kong.Option{
		kong.Name("factory"),
		kong.Description("Runs the dispatcher and its controls."),
		kong.BindTo(ctx, (*context.Context)(nil))}, opts...)...)
}

// exitOnParseError ends factory when parse failed. A usage error (missing
// argument, unknown flag or command) prints the usage and the error on
// stderr and exits 2, as Unix tools do, so stdout stays clean for pipes.
func exitOnParseError(k *kong.Kong, err error) {
	var parseErr *kong.ParseError
	if !errors.As(err, &parseErr) {
		k.FatalIfErrorf(err)
		return
	}
	// PrintUsage writes to the parser's Stdout; --help exits inside parse,
	// before this, so it still prints to stdout.
	k.Stdout = k.Stderr
	_ = parseErr.Context.PrintUsage(false)
	fmt.Fprintln(k.Stderr)
	k.Errorf("%s", err)
	k.Exit(2)
}

// parse reads args into the cli behind k. The answer text is free text, so
// a "--" goes after the bead id and kong takes everything after it as
// positional, even when it starts with "-". A help flag alone in place of
// the text, as in "answer ID --help", asks for answer's help instead.
func parse(k *kong.Kong, args []string) (*kong.Context, error) {
	asksHelp := func(s string) bool { return s == "--help" || s == "-h" }
	if len(args) >= 3 && args[0] == "answer" && args[2] != "--" && !asksHelp(args[1]) &&
		(len(args) > 3 || !asksHelp(args[2])) {
		args = append(append(append([]string{}, args[:2]...), "--"), args[2:]...)
	}
	return k.Parse(args)
}
