// Command factory runs the dispatcher and its controls.
//
//	factory init              onboard the current repo
//	factory add <path>        register a repo that already has .factory/config.toml
//	factory run               run the dispatcher in the foreground
//	factory status            live runs, the merge line, what waits on you
//	factory log [-f] [--bead id] [--event name]
//	factory pause | resume    stop or restart new runs
//	factory cap N             global concurrency cap
//	factory answer <id> "…"   answer an escalation and put the bead back to work
//	factory plan [goal]       talk with the planner in this repo
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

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

const usage = `usage: factory <command>

  init                     onboard the current repo
  add <path>               register a repo that already has .factory/config.toml
  run                      run the dispatcher in the foreground
  status                   live runs, the merge line, what waits on you
  log [-f] [--bead ID] [--event NAME]
                           the event log of every registered repo
  pause | resume           stop or restart new runs (running agents finish)
  cap N                    global cap on concurrent runs
  answer ID "TEXT"         answer an escalation; the bead goes back to work
  plan [GOAL]              talk with the planner (plan-beads) in this repo
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runCmd(ctx, os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "factory:", err)
		os.Exit(1)
	}
}

func runCmd(ctx context.Context, cmd string, args []string) error {
	switch cmd {
	case "init":
		wd, _ := os.Getwd()
		return initrepo.Run(ctx, wd, initrepo.IO{In: os.Stdin, Out: os.Stdout})
	case "add":
		if len(args) != 1 {
			return fmt.Errorf("usage: factory add <path>")
		}
		p, err := filepath.Abs(args[0])
		if err != nil {
			return err
		}
		if _, err := config.LoadRepo(p); err != nil {
			return fmt.Errorf("%s has no usable .factory/config.toml (run factory init there): %w", p, err)
		}
		added, err := config.AddRepo(p)
		if err == nil {
			fmt.Println(map[bool]string{true: "Registered " + p, false: p + " is already registered"}[added])
		}
		return err
	case "run":
		return run(ctx)
	case "status":
		g, repos, err := load(ctx, false)
		if err != nil {
			return err
		}
		for _, r := range repos {
			_ = r.LoadRules(ctx) // without them the repo is read as strict
		}
		fmt.Println(dispatch.Status(ctx, g, repos))
		return nil
	case "log":
		return logCmd(ctx, args)
	case "pause", "resume":
		_, repos, err := load(ctx, false)
		if err != nil {
			return err
		}
		fmt.Println(dispatch.Pause(repos, cmd == "pause"))
		return nil
	case "cap":
		if len(args) != 1 {
			return fmt.Errorf("usage: factory cap N")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 0 {
			return fmt.Errorf("cap must be a whole number ≥ 0")
		}
		if _, err := config.UpdateControl(func(c *config.Control) { c.Cap = n }); err != nil {
			return err
		}
		fmt.Printf("Global cap set to %d.\n", n)
		return nil
	case "answer":
		if len(args) != 2 {
			return fmt.Errorf(`usage: factory answer <bead id> "text"`)
		}
		_, repos, err := load(ctx, false)
		if err != nil {
			return err
		}
		r, err := repoFor(repos, args[0])
		if err != nil {
			return err
		}
		msg, err := dispatch.Answer(ctx, r, args[0], args[1])
		if err == nil {
			fmt.Println(msg)
		}
		return err
	case "plan":
		return plan(ctx, strings.TrimSpace(strings.Join(args, " ")))
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n%s", cmd, usage)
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
				OnError: func(e error) { fmt.Fprintln(os.Stderr, "telegram:", e) }}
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

func logCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	follow := fs.Bool("f", false, "follow")
	bead := fs.String("bead", "", "only this bead")
	ev := fs.String("event", "", "only events starting with this name")
	n := fs.Int("n", 50, "lines of history")
	if err := fs.Parse(args); err != nil {
		return err
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	filter := events.Filter{Bead: *bead, Event: *ev}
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
	if len(shown) > *n {
		shown = shown[len(shown)-*n:]
	}
	for _, e := range shown {
		fmt.Println(events.Format(e))
	}
	if !*follow {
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

// plan opens an interactive Claude Code session in the current repo with the
// factory skills loaded and the repo's plan model, starting plan-beads on the
// goal when one is given. It replaces this process, so the terminal is
// Claude's.
func plan(ctx context.Context, goal string) error {
	wd, _ := os.Getwd()
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return fmt.Errorf("not in a git checkout")
	}
	repo := strings.TrimSpace(string(out))
	cfg, err := config.LoadRepo(repo)
	if err != nil {
		return fmt.Errorf("%s has no usable .factory/config.toml (run factory init): %w", repo, err)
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
	argv := []string{"claude", "--plugin-dir", dir, "--model", cfg.Models.Plan}
	if goal != "" {
		argv = append(argv, "--", "/factory:plan-beads plan "+goal)
	}
	if err := os.Chdir(repo); err != nil {
		return err
	}
	return syscall.Exec(bin, argv, os.Environ())
}
