package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/initrepo"
)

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
	g, repos, err := load(true)
	if err != nil {
		fmt.Printf("sign-ins not checked: %v\n", err)
		return nil
	}
	if err := signedIn(ctx, dispatch.NewDockerWorkspace(g.Containers), g.Containers, repos); err != nil {
		return fmt.Errorf("doctor: %w", err)
	}
	return nil
}
