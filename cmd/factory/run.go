package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/notify"
)

type runCmd struct{}

func (runCmd) Run(ctx context.Context) error { return run(ctx) }

func run(ctx context.Context) error {
	lock, err := dispatch.Lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	configPath := config.GlobalPath()
	var configStamp time.Time
	if st, err := os.Stat(configPath); err == nil {
		configStamp = st.ModTime()
	}
	g, repos, err := load(true)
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
	d := dispatch.New(g, repos, agent.Backends(), n, os.Stdout)
	ws := dispatch.NewDockerWorkspace(g.Containers)
	if err := signedIn(ctx, ws, g.Containers, repos); err != nil {
		return err
	}
	ws.Logf = func(format string, a ...any) { fmt.Printf("factory: "+format+"\n", a...) }
	d.Workspace = ws
	if len(g.Tart.Images) > 0 {
		d.Tart = dispatch.NewTartWorkspace(g.Tart, ws)
	}
	d.SetConfigFile(configPath, configStamp)
	fmt.Printf("factory: %d repo(s), cap %d, auto-merge %v. Ctrl-C stops new work and releases running beads.\n", len(repos), g.Cap, g.AutoMerge)
	return d.Run(ctx)
}

// signedIn checks, in the image runs use, that every provider the repos
// name a model of is signed in, so a missing or lapsed sign-in stops the
// start rather than a run.
func signedIn(ctx context.Context, ws *dispatch.DockerWorkspace, c config.Containers, repos []*dispatch.Repo) error {
	providers := agent.Used(repoConfigs(repos)...)
	if len(providers) == 0 {
		return nil
	}
	err := repos[0].LoadRules(ctx) // the image is built from the default branch
	var image string
	if err == nil {
		image, err = ws.Image(ctx, repos[0])
	}
	if err != nil {
		// Runs would fail on the same build, and say so; the sign-ins
		// can wait for an image that builds.
		fmt.Printf("factory: sign-ins not checked: building the image to check them in: %v\n", err)
		return nil
	}
	return checkSignIns(ctx, c, image, providers, os.Stdout)
}
