package main

import (
	"context"
	"errors"
	"os"
	"runtime"

	"github.com/ericschaal/factory/internal/container"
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
