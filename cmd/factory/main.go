// Command factory runs the dispatcher and its controls.
//
//	factory init              onboard the current repo
//	factory add <path>        register a repo that already has .factory/config.toml
//	factory run               run the dispatcher in the foreground
//	factory status            live runs, the merge line, what waits on you
//	factory log [-f] [--bead id] [--event name] [-n N]
//	factory pause | resume    stop or restart new runs
//	factory cap N             global concurrency cap
//	factory answer <id> "…"   answer an escalation and put the bead back to work
//	factory drop <id>         ask the dispatcher to drop a bead
//	factory plan [goal]       talk with the product owner in this repo; it files beads into the Backlog
//	factory select <id>...    select ready Backlog beads into the pipeline, allowing the risks they name
//	factory board             serve the board on this machine: every bead by column; drag a ready one to select it
//	factory refine [repo]     a backlog refinement round now
//	factory beads apply FILE  file or groom the product owner's beads (--schema: the plan's schema)
//	factory doctor            check that docker keeps agent runs off the host and the LAN
//	factory hook pretool      judge an agent's tool call against its run's policy (agy runs it)
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/board"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/initrepo"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/plugin"
	"github.com/ericschaal/factory/web"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// cli is the command line: one struct per command, each with its own --help.
type cli struct {
	Init   initCmd   `cmd:"" help:"Onboard the current repo."`
	Add    addCmd    `cmd:"" help:"Register a repo that already has .factory/config.toml."`
	Run    runCmd    `cmd:"" help:"Run the dispatcher in the foreground."`
	Status statusCmd `cmd:"" help:"Live runs, the merge line, what waits on you."`
	Log    logCmd    `cmd:"" help:"The event log of every registered repo."`
	Pause  pauseCmd  `cmd:"" help:"Stop new runs (running agents finish)."`
	Resume resumeCmd `cmd:"" help:"Restart new runs."`
	Cap    capCmd    `cmd:"" help:"Global cap on concurrent runs."`
	Answer answerCmd `cmd:"" help:"Answer an escalation; the bead goes back to work."`
	Drop   dropCmd   `cmd:"" help:"Ask the dispatcher to drop a bead."`
	Plan   planCmd   `cmd:"" help:"Talk with the product owner (plan-beads) in this repo; it files beads into the Backlog."`
	Select selectCmd `cmd:"" help:"Select ready Backlog beads into the pipeline, allowing the risks they name."`
	Board  boardCmd  `cmd:"" help:"Serve the board on this machine until you stop it: every bead by column, live; select or drop from it."`
	Refine refineCmd `cmd:"" help:"Ask for a backlog refinement round now."`
	Beads  beadsCmd  `cmd:"" help:"The product owner's door to bd."`
	Doctor doctorCmd `cmd:"" help:"Check that docker can run agents safely here."`
	Hook   hookCmd   `cmd:"" hidden:"" help:"Hooks the agent CLIs run."`
	MCP    mcpCmd    `cmd:"" name:"mcp" hidden:"" help:"The planner's door to one repo's beads and GitHub, as an MCP server on stdio."`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var c cli
	k := newParser(&c, ctx)
	kc, err := parse(k, os.Args[1:])
	exitOnParseError(k, err)
	if err := kc.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "factory:", err)
		os.Exit(1)
	}
}

func newParser(c *cli, ctx context.Context, opts ...kong.Option) *kong.Kong {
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

type initCmd struct{}

func (initCmd) Run(ctx context.Context) error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	return initrepo.Run(ctx, wd, initrepo.IO{In: os.Stdin, Out: os.Stdout})
}

type addCmd struct {
	Path string `arg:"" help:"Repo to register." type:"path"`
}

func (c addCmd) Run() error {
	p := filepath.Clean(c.Path)
	if _, err := config.LoadRepo(p); err != nil {
		return fmt.Errorf("%s has no usable .factory/config.toml (run factory init there): %w", p, err)
	}
	added, err := config.AddRepo(p)
	if err == nil {
		fmt.Println(map[bool]string{true: "Registered " + p, false: p + " is already registered"}[added])
	}
	return err
}

type runCmd struct{}

func (runCmd) Run(ctx context.Context) error { return run(ctx) }

type statusCmd struct{}

func (statusCmd) Run(ctx context.Context) error {
	g, repos, err := load(ctx, false)
	if err != nil {
		return err
	}
	loadRules(ctx, repos, os.Stderr)
	fmt.Println(dispatch.Status(ctx, g, config.DefaultControl(), repos, time.Now()))
	return nil
}

// loadRules reads each repo's branch rules, warning on w for a repo whose
// rules cannot be read: without them it is read as strict.
func loadRules(ctx context.Context, repos []*dispatch.Repo, w io.Writer) {
	for _, r := range repos {
		if err := r.LoadRules(ctx); err != nil {
			fmt.Fprintf(w, "%s: could not read branch rules, shown as strict: %v\n", r.Name, err)
		}
	}
}

type pauseCmd struct{}

func (pauseCmd) Run(ctx context.Context) error { return setPaused(ctx, true) }

type resumeCmd struct{}

func (resumeCmd) Run(ctx context.Context) error { return setPaused(ctx, false) }

func setPaused(ctx context.Context, paused bool) error {
	_, repos, err := load(ctx, false)
	if err != nil {
		return err
	}
	fmt.Println(dispatch.Pause(config.DefaultControl(), repos, paused))
	return nil
}

type capCmd struct {
	N int `arg:"" help:"Maximum concurrent runs (0 or more)."`
}

func (c capCmd) Run() error {
	if c.N < 0 {
		return fmt.Errorf("cap must be a whole number ≥ 0")
	}
	if _, err := config.UpdateControl(func(ct *config.Control) { ct.Cap = c.N }); err != nil {
		return err
	}
	fmt.Printf("Global cap set to %d.\n", c.N)
	return nil
}

type answerCmd struct {
	ID   string `arg:"" help:"Bead id."`
	Text string `arg:"" help:"Your answer."`
}

func (c answerCmd) Run(ctx context.Context) error {
	_, repos, err := load(ctx, false)
	if err != nil {
		return err
	}
	r, err := repoFor(ctx, repos, c.ID)
	if err != nil {
		return err
	}
	msg, err := dispatch.Answer(ctx, r, c.ID, c.Text)
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

type dropCmd struct {
	ID string `arg:"" help:"Bead id."`
}

func (c dropCmd) Run(ctx context.Context) error {
	_, repos, err := load(ctx, false)
	if err != nil {
		return err
	}
	r, err := repoFor(ctx, repos, c.ID)
	if err != nil {
		return err
	}
	msg, err := dispatch.Drop(ctx, r, c.ID)
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

type selectCmd struct {
	IDs []string `arg:"" name:"id" help:"Backlog bead ids."`
}

// Run selects each bead in turn and says what it did; a bead that cannot
// be selected is reported and the rest still go.
func (c selectCmd) Run(ctx context.Context) error {
	_, repos, err := load(ctx, false)
	if err != nil {
		return err
	}
	var failed []string
	for _, id := range c.IDs {
		r, err := repoFor(ctx, repos, id)
		if err == nil {
			var msg string
			if msg, err = dispatch.Select(ctx, r, id, ""); err == nil {
				fmt.Println(msg)
				continue
			}
		}
		fmt.Fprintln(os.Stderr, err)
		failed = append(failed, id)
	}
	if len(failed) > 0 {
		return fmt.Errorf("not selected: %s", strings.Join(failed, " "))
	}
	return nil
}

type boardCmd struct{}

// Run serves the board on a random loopback port and prints its link, with
// the key in it, in this terminal only. The key lives as long as this
// process: stopping it locks every page it served.
func (boardCmd) Run(ctx context.Context) error {
	_, repos, err := load(ctx, false)
	if err != nil {
		return err
	}
	var rs []board.Repo
	for _, r := range repos {
		rs = append(rs, dispatch.BoardRepo(r))
	}
	s, err := board.New(rs, web.Page)
	if err != nil {
		return err
	}
	l, url, err := s.Listen()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	fmt.Printf("The board is at\n\n  %s\n\nOpen it in your browser; the link carries its key, so share it with no one. Ctrl-C stops it.\n", url)
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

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

// load reads the global config and every registered repo. withPlugin
// materializes each repo's plugin (only the dispatcher needs it).
func load(ctx context.Context, withPlugin bool) (*config.Global, []*dispatch.Repo, error) {
	g, err := config.LoadGlobal()
	if err != nil {
		return nil, nil, err
	}
	var repos []*dispatch.Repo
	for _, e := range g.Repos {
		cfg, err := config.LoadRepo(e.Path)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", e.Path, err)
		}
		r := dispatch.NewRepo(e.Path, cfg)
		r.Mirror = filepath.Join(g.Containers.Mirrors, r.Name)
		if withPlugin {
			if r.PluginDir, err = plugin.Materialize(r.Name, e.Path); err != nil {
				return nil, nil, err
			}
		}
		repos = append(repos, r)
	}
	if len(repos) == 0 {
		return nil, nil, fmt.Errorf("no repos registered: run `factory init` in a repo")
	}
	return g, repos, nil
}

// repoFor finds the registered repo whose bd knows bead, trying the current
// directory's repo first.
func repoFor(ctx context.Context, repos []*dispatch.Repo, bead string) (*dispatch.Repo, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	r, err := findRepo(wd, repos, bead, func(r *dispatch.Repo) (bool, error) {
		_, err := r.BD.Show(ctx, bead)
		if errors.Is(err, beads.ErrNotFound) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return r, err
}

// findRepo picks the repo that has bead: the one containing wd if it does,
// else the only other one that does. has errs when it cannot tell; with no
// match, the first such error is returned, as the likelier cause.
func findRepo(wd string, repos []*dispatch.Repo, bead string, has func(*dispatch.Repo) (bool, error)) (*dispatch.Repo, error) {
	var lookupErr error
	check := func(r *dispatch.Repo) bool {
		ok, err := has(r)
		if err != nil && lookupErr == nil {
			lookupErr = fmt.Errorf("looking for bead %s in repo %s: %w", bead, r.Name, err)
		}
		return err == nil && ok
	}
	var here *dispatch.Repo
	for _, r := range repos {
		if contains(r, wd) {
			here = r
			break
		}
	}
	if here != nil && check(here) {
		return here, nil
	}
	var found []*dispatch.Repo
	for _, r := range repos {
		if r != here && check(r) {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		if lookupErr != nil {
			return nil, lookupErr
		}
		return nil, fmt.Errorf("no registered repo has bead %s", bead)
	case 1:
		return found[0], nil
	}
	var names []string
	for _, r := range found {
		names = append(names, r.Name)
	}
	return nil, fmt.Errorf("bead %s is in several registered repos (%s); run it inside the one you mean", bead, strings.Join(names, ", "))
}

// contains reports whether path is r's directory or inside it.
func contains(r *dispatch.Repo, path string) bool {
	rel, err := filepath.Rel(r.Path, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func run(ctx context.Context) error {
	lock, err := dispatch.Lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	g, repos, err := load(ctx, true)
	if err != nil {
		return err
	}
	var n notify.Notifier = notify.Noop{}
	if g.Telegram.ChatID != 0 {
		token, err := notify.TokenFromKeychain()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Telegram off:", err)
		} else {
			n = &notify.Telegram{Token: token, ChatID: g.Telegram.ChatID,
				ThreadsPath: filepath.Join(config.Home(), "telegram-threads.json"),
				OnError:     func(e error) { fmt.Fprintln(os.Stderr, "telegram:", e) }}
		}
	}
	for _, r := range repos {
		r.Log.Tee = os.Stdout
	}
	dctx, err := container.PinContext(ctx, container.Docker{})
	if err != nil {
		return fmt.Errorf("pinning the docker context for this run: %w", err)
	}
	if dctx == "" {
		fmt.Printf("factory: docker at DOCKER_HOST %s, no context pinned\n", os.Getenv("DOCKER_HOST"))
	} else {
		fmt.Printf("factory: docker context %s pinned for this run\n", dctx)
	}
	if !container.Doctor(ctx, container.Docker{}, runtime.GOOS, os.Stdout) {
		return errors.New("docker can't run agents safely here: fix what `factory doctor` failed")
	}
	if _, err := os.Stat(g.Containers.ClaudeEnvFile); err != nil {
		return fmt.Errorf("claude runs need its token in %s, a line CLAUDE_CODE_OAUTH_TOKEN=<token from `claude setup-token`>: %w", g.Containers.ClaudeEnvFile, err)
	}
	d := dispatch.New(g, repos, agent.Backends(), n, os.Stdout)
	d.Workspace = dispatch.NewDockerWorkspace(g.Containers)
	c, _ := config.LoadControl()
	fmt.Printf("factory: %d repo(s), cap %d, auto-merge %v. Ctrl-C stops new work and releases running beads.\n", len(repos), c.Cap, g.AutoMerge)
	return d.Run(ctx)
}

type logCmd struct {
	Follow bool   `short:"f" help:"Follow new events."`
	Bead   string `help:"Only this bead." placeholder:"ID"`
	Event  string `help:"Only events starting with this name." placeholder:"NAME"`
	N      int    `short:"n" default:"50" help:"Lines of history."`
}

func (c logCmd) Run(ctx context.Context) error {
	if c.N < 0 {
		return fmt.Errorf("-n must be 0 or more")
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	filter := events.Filter{Bead: c.Bead, Event: c.Event}
	paths := make([]string, len(g.Repos))
	offs := make([]int64, len(g.Repos))
	var all []events.Event
	for i, r := range g.Repos {
		paths[i] = events.Path(r.Path)
		var evs []events.Event
		evs, offs[i], _ = events.ReadFrom(paths[i], 0)
		all = append(all, evs...)
	}
	sortEvents(all)
	var shown []events.Event
	for _, e := range all {
		if filter.Match(e) {
			shown = append(shown, e)
		}
	}
	if len(shown) > c.N {
		shown = shown[len(shown)-c.N:]
	}
	for _, e := range shown {
		fmt.Println(events.Format(e))
	}
	if !c.Follow {
		return nil
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		for i, p := range paths {
			var evs []events.Event
			evs, offs[i], _ = events.ReadFrom(p, offs[i])
			for _, e := range evs {
				if filter.Match(e) {
					fmt.Println(events.Format(e))
				}
			}
		}
	}
}

func sortEvents(evs []events.Event) {
	slices.SortStableFunc(evs, func(a, b events.Event) int { return a.Time.Compare(b.Time) })
}

type doctorCmd struct {
	ColimaYAML bool `name:"colima-yaml" help:"Print the Colima profile for agent runs on a Mac and exit."`
}

func (c doctorCmd) Run(ctx context.Context) error {
	if c.ColimaYAML {
		_, err := os.Stdout.Write(container.ColimaProfile())
		return err
	}
	if !container.Doctor(ctx, container.Docker{}, runtime.GOOS, os.Stdout) {
		return errors.New("doctor: a check failed")
	}
	return nil
}

type mcpCmd struct {
	Repo string `required:"" help:"The repo's path, fixed for the server's life."`
}

// Run serves the door on stdin and stdout until the session ends. The repo
// comes from the command line factory plan wrote, never from a tool call.
func (c mcpCmd) Run(ctx context.Context) error {
	cfg, err := config.LoadRepo(c.Repo)
	if err != nil {
		return err
	}
	s, err := dispatch.Door(dispatch.NewRepo(c.Repo, cfg), &github.Client{Dir: c.Repo})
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
	Apply applyCmd `cmd:"" help:"Check a plan (JSON) and file or groom its beads in this repo."`
}

type applyCmd struct {
	File   string `arg:"" optional:"" help:"The plan, as JSON; - reads stdin."`
	Schema bool   `help:"Print the plan's JSON Schema and exit."`
}

// Run checks the whole plan against the repo's beads first, so a rejected
// plan writes nothing; the errors say what to fix. It files into the
// Backlog only: the lead selects ready beads with factory select.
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
	repo, cfg, err := cwdRepo(ctx)
	if err != nil {
		return err
	}
	r := dispatch.NewRepo(repo, cfg)
	p, err := dispatch.CheckPlan(ctx, r, raw)
	if err != nil {
		return fmt.Errorf("the plan was rejected; nothing was written. Fix every error and apply it again:\n%w", err)
	}
	table, err := dispatch.ApplyPlan(ctx, r, p, cfg.Models.Plan.First(), "interactive")
	fmt.Print(table)
	return err
}

func readFileOrStdin(f string) ([]byte, error) {
	if f == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(f)
}

// cwdRepo is the repo of the current directory and its factory config.
func cwdRepo(ctx context.Context) (string, *config.Repo, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", nil, err
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", nil, fmt.Errorf("not in a git checkout")
	}
	repo := strings.TrimSpace(string(out))
	cfg, err := config.LoadRepo(repo)
	if err != nil {
		return "", nil, fmt.Errorf("%s has no usable .factory/config.toml (run factory init): %w", repo, err)
	}
	return repo, cfg, nil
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
