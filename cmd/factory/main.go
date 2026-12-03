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
//	factory plan [goal]       talk with the product owner in this repo
//	factory refine [repo]     a backlog refinement round now
//	factory beads apply FILE  file or groom the product owner's beads (--schema: the plan's schema)
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/initrepo"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/plugin"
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
	Plan   planCmd   `cmd:"" help:"Talk with the product owner (plan-beads) in this repo."`
	Refine refineCmd `cmd:"" help:"Ask for a backlog refinement round now."`
	Beads  beadsCmd  `cmd:"" help:"The product owner's door to bd."`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var c cli
	k := newParser(&c, ctx)
	kc, err := parse(k, os.Args[1:])
	k.FatalIfErrorf(err)
	if err := kc.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "factory:", err)
		os.Exit(1)
	}
}

func newParser(c *cli, ctx context.Context) *kong.Kong {
	return kong.Must(c,
		kong.Name("factory"),
		kong.Description("Runs the dispatcher and its controls."),
		kong.UsageOnError(),
		kong.BindTo(ctx, (*context.Context)(nil)))
}

// parse reads args into the cli behind k. The answer text is free text, so
// a "--" goes after the bead id and kong takes everything after it as
// positional, even when it starts with "-".
func parse(k *kong.Kong, args []string) (*kong.Context, error) {
	if len(args) >= 3 && args[0] == "answer" && args[2] != "--" && args[1] != "--help" && args[1] != "-h" {
		args = append(append(append([]string{}, args[:2]...), "--"), args[2:]...)
	}
	return k.Parse(args)
}

type initCmd struct{}

func (initCmd) Run(ctx context.Context) error {
	wd, _ := os.Getwd()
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
	for _, r := range repos {
		_ = r.LoadRules(ctx) // without them the repo is read as strict
	}
	fmt.Println(dispatch.Status(ctx, g, repos))
	return nil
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
	fmt.Println(dispatch.Pause(repos, paused))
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
	r, err := repoFor(repos, c.ID)
	if err != nil {
		return err
	}
	msg, err := dispatch.Answer(ctx, r, c.ID, c.Text)
	if err == nil {
		fmt.Println(msg)
	}
	return err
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
	wd, _ := os.Getwd()
	for _, r := range repos {
		rel, err := filepath.Rel(r.Path, wd)
		if c.Repo == r.Name || c.Repo == "" && err == nil && !strings.HasPrefix(rel, "..") {
			msg, err := dispatch.RequestRefine(r)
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
		name := filepath.Base(e.Path)
		r := &dispatch.Repo{Name: name, Path: e.Path, Cfg: cfg,
			BD: &beads.Client{Dir: e.Path}, GH: &github.Client{Dir: e.Path},
			Git: &gitx.Repo{Dir: e.Path}, Log: events.Open(e.Path, name)}
		if withPlugin {
			if r.PluginDir, err = plugin.Materialize(name, e.Path); err != nil {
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

// repoFor finds the repo a bead belongs to: the current directory's repo if
// registered, else the only repo whose bd knows the bead.
func repoFor(repos []*dispatch.Repo, bead string) (*dispatch.Repo, error) {
	wd, _ := os.Getwd()
	for _, r := range repos {
		if rel, err := filepath.Rel(r.Path, wd); err == nil && !strings.HasPrefix(rel, "..") {
			return r, nil
		}
	}
	for _, r := range repos {
		if _, err := r.BD.Show(context.Background(), bead); err == nil {
			return r, nil
		}
	}
	return nil, fmt.Errorf("no registered repo has bead %s", bead)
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
	d := dispatch.New(g, repos, &agent.Claude{}, n, os.Stdout)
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
	type src struct {
		path string
		off  int64
	}
	var srcs []*src
	var all []events.Event
	for _, r := range g.Repos {
		p := events.Path(r.Path)
		evs, _ := events.Read(p)
		all = append(all, evs...)
		st, _ := os.Stat(p)
		s := &src{path: p}
		if st != nil {
			s.off = st.Size()
		}
		srcs = append(srcs, s)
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
		for _, s := range srcs {
			f, err := os.Open(s.path)
			if err != nil {
				continue
			}
			if _, err := f.Seek(s.off, io.SeekStart); err == nil {
				b, _ := io.ReadAll(f)
				// Only whole lines; a partial last line waits for the next poll.
				if i := strings.LastIndexByte(string(b), '\n'); i >= 0 {
					s.off += int64(i + 1)
					for _, e := range events.Decode(b[:i+1]) {
						if filter.Match(e) {
							fmt.Println(events.Format(e))
						}
					}
				}
			}
			f.Close()
		}
	}
}

func sortEvents(evs []events.Event) {
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].Time.Before(evs[j].Time) })
}

type beadsCmd struct {
	Apply applyCmd `cmd:"" help:"Check a plan (JSON) and file or groom its beads in this repo."`
}

type applyCmd struct {
	File   string `arg:"" optional:"" help:"The plan, as JSON; - reads stdin."`
	Schema bool   `help:"Print the plan's JSON Schema and exit."`
}

// Run checks the whole plan against the repo's beads first, so a rejected
// plan writes nothing; the errors say what to fix.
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
	r := &dispatch.Repo{Name: filepath.Base(repo), Path: repo, Cfg: cfg, BD: &beads.Client{Dir: repo},
		GH: &github.Client{Dir: repo}, Git: &gitx.Repo{Dir: repo}, Log: events.Open(repo, filepath.Base(repo))}
	p, err := dispatch.CheckPlan(ctx, r, raw)
	if err != nil {
		return fmt.Errorf("the plan was rejected; nothing was written. Fix every error and apply it again:\n%w", err)
	}
	table, err := dispatch.ApplyPlan(ctx, r, p, cfg.Models.Plan, "interactive")
	fmt.Print(table)
	if p.Question != nil {
		fmt.Println("\n" + p.Question.Text())
	}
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
	wd, _ := os.Getwd()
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
// with the repo's plan model, confined to planning (dispatch.OwnerSession).
// With no goal the skill asks what to plan. It replaces this process, so the
// terminal is Claude's.
func plan(ctx context.Context, goal string) error {
	repo, cfg, err := cwdRepo(ctx)
	if err != nil {
		return err
	}
	// Its own copy: rewriting the dispatcher's while it runs would pull the
	// skills out from under a live run.
	dir, err := plugin.Materialize(filepath.Base(repo)+"-plan", repo)
	if err != nil {
		return err
	}
	bin, err := exec.LookPath("claude")
	if err != nil {
		return err
	}
	plans := filepath.Join(config.Home(), "plans", filepath.Base(repo))
	if err := os.MkdirAll(plans, 0o755); err != nil {
		return err
	}
	argv := append([]string{"claude"}, (&agent.Claude{}).InteractiveArgs(
		dispatch.OwnerSession(repo, cfg.Models.Plan, dir, planPrompt(goal), plans))...)
	if err := os.Chdir(repo); err != nil {
		return err
	}
	return syscall.Exec(bin, argv, os.Environ())
}

// planPrompt starts plan-beads on the goal, or with no mode so it asks for
// one.
func planPrompt(goal string) string {
	if goal == "" {
		return "/factory:plan-beads"
	}
	return "/factory:plan-beads plan " + goal
}
