package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ericschaal/factory/internal/board"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/web"
)

type statusCmd struct{}

func (statusCmd) Run(ctx context.Context) error {
	g, repos, err := load(false)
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

func (pauseCmd) Run() error { return setPaused(true) }

type resumeCmd struct{}

func (resumeCmd) Run() error { return setPaused(false) }

func setPaused(paused bool) error {
	_, repos, err := load(false)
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
	_, repos, err := load(false)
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
	_, repos, err := load(false)
	if err != nil {
		return err
	}
	r, err := repoFor(ctx, repos, c.ID)
	if err != nil {
		return err
	}
	msg, err := dispatch.Drop(ctx, r, c.ID, "")
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

type queueCmd struct {
	IDs []string `arg:"" name:"id" help:"Bead ids."`
}

// Run is the lead's Queue it on each bead in turn, and says what it did; a
// bead that cannot be queued is reported and the rest still go.
func (c queueCmd) Run(ctx context.Context) error {
	_, repos, err := load(false)
	if err != nil {
		return err
	}
	var failed []string
	for _, id := range c.IDs {
		r, err := repoFor(ctx, repos, id)
		if err == nil {
			var msg string
			if msg, err = dispatch.Queue(ctx, r, id, ""); err == nil {
				fmt.Println(msg)
				continue
			}
		}
		fmt.Fprintln(os.Stderr, err)
		failed = append(failed, id)
	}
	if len(failed) > 0 {
		return fmt.Errorf("not queued: %s", strings.Join(failed, " "))
	}
	return nil
}

type laterCmd struct {
	ID string `arg:"" help:"Bead id."`
}

// Run is the lead's Not now: the bead waits in Later until they queue it.
func (c laterCmd) Run(ctx context.Context) error {
	_, repos, err := load(false)
	if err != nil {
		return err
	}
	r, err := repoFor(ctx, repos, c.ID)
	if err != nil {
		return err
	}
	msg, err := dispatch.Later(ctx, r, c.ID, "")
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

type goalCmd struct {
	Done   goalDoneCmd   `cmd:"" help:"The goal is done: it is removed from the product brief."`
	NotYet goalNotYetCmd `cmd:"" name:"not-yet" help:"The goal is not done: you are asked again in a week."`
}

type goalDoneCmd struct {
	ID string `arg:"" help:"Goal id."`
}

// Run removes the idle goal from its repo's brief.
func (c goalDoneCmd) Run(ctx context.Context) error {
	return answerGoal(ctx, c.ID, dispatch.GoalDone)
}

type goalNotYetCmd struct {
	ID string `arg:"" help:"Goal id."`
}

// Run records the lead's Not yet on the idle goal.
func (c goalNotYetCmd) Run(ctx context.Context) error {
	return answerGoal(ctx, c.ID, dispatch.GoalNotYet)
}

// answerGoal answers the question on goal id in the repo whose brief has it.
func answerGoal(ctx context.Context, id string, answer func(context.Context, *dispatch.Repo, string, time.Time) (string, error)) error {
	_, repos, err := load(false)
	if err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	r, err := findRepo(wd, repos, sought{"goal", id, "'s brief"}, func(r *dispatch.Repo) (bool, error) {
		b, err := dispatch.LoadBrief(ctx, r)
		return slices.Contains(b.GoalIDs(), id), err
	})
	if err != nil {
		return err
	}
	msg, err := answer(ctx, r, id, time.Now())
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

type approveCmd struct {
	IDs []string `arg:"" name:"id" help:"Shaped bead ids."`
}

// Run approves the risks each bead names; a bead that cannot be approved is
// reported and the rest still go.
func (c approveCmd) Run(ctx context.Context) error {
	_, repos, err := load(false)
	if err != nil {
		return err
	}
	var failed []string
	for _, id := range c.IDs {
		r, err := repoFor(ctx, repos, id)
		if err == nil {
			var msg string
			if msg, err = dispatch.Approve(ctx, r, id, ""); err == nil {
				fmt.Println(msg)
				continue
			}
		}
		fmt.Fprintln(os.Stderr, err)
		failed = append(failed, id)
	}
	if len(failed) > 0 {
		return fmt.Errorf("not approved: %s", strings.Join(failed, " "))
	}
	return nil
}

type boardCmd struct{}

// Run serves the board on a random loopback port and prints its link, with
// the key in it, in this terminal only. The key lives as long as this
// process: stopping it locks every page it served.
func (boardCmd) Run(ctx context.Context) error {
	_, repos, err := load(false)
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
	refreshed := make(chan error, 1)
	go func() { refreshed <- s.Run(ctx) }()
	fmt.Printf("The board is at\n\n  %s\n\nOpen it in your browser; the link carries its key, so share it with no one. Ctrl-C stops it.\n", url)
	err = srv.Serve(l)
	stop()
	if rerr := <-refreshed; !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(err, rerr)
	}
	return nil
}
