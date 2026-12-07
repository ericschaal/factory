package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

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
