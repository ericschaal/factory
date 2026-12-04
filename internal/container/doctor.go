package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"

	factory "github.com/ericschaal/factory"
)

// DefaultImage is the tag of the factory's default image.
const DefaultImage = "factory-default"

// probeImage is what the probe runs in when the default image is not built.
const probeImage = "busybox:1.37"

// Firewall is the provision script of the embedded Colima profile: the
// firewall rules that keep containers off the host and the local network.
func Firewall() (string, error) {
	var p struct {
		Provision []struct {
			Mode   string `yaml:"mode"`
			Script string `yaml:"script"`
		} `yaml:"provision"`
	}
	if err := yaml.Unmarshal(factory.Colima, &p); err != nil {
		return "", err
	}
	for _, s := range p.Provision {
		if s.Mode == "system" && s.Script != "" {
			return s.Script, nil
		}
	}
	return "", errors.New("colima profile: no system provision script")
}

// Doctor checks that the docker runtime here can run agents safely: the
// daemon answers, the factory's network exists without traffic between its
// containers, and a container on it reaches the internet but not the host,
// the Mac or the local network. It writes each check and, for a failure, the
// fix for goos, to w, and reports whether every check passed.
func Doctor(ctx context.Context, d Docker, goos string, w io.Writer) bool {
	report := func(ok bool, format string, a ...any) {
		mark := "ok  "
		if !ok {
			mark = "FAIL"
		}
		fmt.Fprintf(w, "%s  %s\n", mark, fmt.Sprintf(format, a...))
	}
	if _, err := d.Output(ctx, "info", "--format", "{{.ServerVersion}}"); err != nil {
		report(false, "docker answers: %v", err)
		fmt.Fprintln(w, fix(goos))
		return false
	}
	dctx, _ := d.Output(ctx, "context", "show")
	report(true, "docker answers (context %s)", strings.TrimSpace(string(dctx)))
	if err := d.NetworkEnsure(ctx, Network); err != nil {
		report(false, "network %s: %v", Network, err)
		return false
	}
	report(true, "network %s, no traffic between its containers", Network)
	gateway, err := d.NetworkGateway(ctx, Network)
	if err != nil {
		report(false, "%v", err)
		return false
	}
	image := DefaultImage
	if !d.ImageExists(ctx, image) {
		image = probeImage
	}
	ts := Targets(gateway)
	out, err := d.Output(ctx, "run", "--rm", "--network", Network, "--entrypoint", "sh", image, "-c", ProbeScript(ts))
	if err != nil {
		report(false, "probe container (%s): %v", image, err)
		return false
	}
	ok := true
	for _, c := range Judge(ts, string(out)) {
		got := "not reached"
		switch {
		case !c.Known:
			got = "no answer from the probe"
		case c.Reached:
			got = "reached"
		}
		report(c.OK(), "%s %s:%d %s", c.What, c.Host, c.Port, got)
		ok = ok && c.OK()
	}
	if !ok {
		fmt.Fprintln(w, fix(goos))
	}
	return ok
}

// fix says how to set up a runtime that passes, on goos.
func fix(goos string) string {
	if goos == "darwin" {
		return `
Run agents in the factory's Colima profile, whose VM firewall keeps
containers off the Mac and the local network:

  mkdir -p ~/.factory/mirrors ~/.colima/factory
  factory doctor --colima-yaml > ~/.colima/factory/colima.yaml
  colima start factory
  docker context use colima-factory`
	}
	rules, err := Firewall()
	if err != nil {
		return "fix: " + err.Error()
	}
	return `
Start docker, and add these firewall rules as root, now and at every boot,
so containers stay off the host and the local network:

` + rules
}
