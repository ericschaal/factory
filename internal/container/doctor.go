package container

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	factory "github.com/ericschaal/factory"
)

// DefaultImage is the tag of the factory's default image.
const DefaultImage = "factory-default"

// probeImage is what the probe runs in when the default image is not built.
const probeImage = "busybox:1.37"

// ColimaProfile is the Colima profile for agent runs, with the firewall
// script as a provision step that runs on every boot.
func ColimaProfile() []byte {
	var b strings.Builder
	b.Write(factory.Colima)
	b.WriteString("\nprovision:\n  - mode: system\n    script: |\n")
	for _, line := range strings.SplitAfter(string(factory.Firewall), "\n") {
		if strings.TrimSpace(line) != "" {
			b.WriteString("      ")
		}
		b.WriteString(line)
	}
	return []byte(b.String())
}

// Doctor checks that the docker runtime here can run agents safely: the
// daemon answers, the factory's network exists without traffic between its
// containers, a container on it reaches the internet by address and by name
// but not the docker host, the Mac or the local network, and a container on
// the default bridge (a docker build) reaches the internet too. So that not
// reaching the host proves something, the doctor listens there itself, and on
// the Mac. It writes each check and, for a failure, the fix for goos, to w,
// and reports whether it passed.
func Doctor(ctx context.Context, d Docker, goos string, w io.Writer) bool {
	line := func(s Status, format string, a ...any) {
		mark := map[Status]string{OK: "ok  ", Fail: "FAIL", Unverified: "??  "}[s]
		fmt.Fprintf(w, "%s  %s\n", mark, fmt.Sprintf(format, a...))
	}
	failed := func(format string, a ...any) bool {
		line(Fail, format, a...)
		fmt.Fprintln(w, fix(goos))
		return false
	}
	if _, err := d.Output(ctx, "info", "--format", "{{.ServerVersion}}"); err != nil {
		return failed("docker answers: %v", err)
	}
	outContext, _ := d.Output(ctx, "context", "show")
	dockerContext := strings.TrimSpace(string(outContext))
	line(OK, "docker answers (context %s)", dockerContext)
	if err := d.NetworkEnsure(ctx, Network); err != nil {
		line(Fail, "network %s: %v", Network, err)
		return false
	}
	line(OK, "network %s, no traffic between its containers", Network)
	gateway, err := d.NetworkGateway(ctx, Network)
	if err != nil {
		line(Fail, "%v", err)
		return false
	}

	hostPort, stop, err := d.listen(ctx)
	if err != nil {
		line(Fail, "listener on the docker host: %v", err)
		return false
	}
	defer stop()
	macPort := 0
	if goos == "darwin" {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			line(Fail, "listener on the Mac: %v", err)
			return false
		}
		defer l.Close()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		macPort = l.Addr().(*net.TCPAddr).Port
	}

	image := DefaultImage
	if !d.ImageExists(ctx, image) {
		image = probeImage
	}
	probe := func(network string, ts []Target) (string, error) {
		out, err := d.Output(ctx, "run", "--rm", "--network", network, "--entrypoint", "sh", image, "-c", ProbeScript(ts))
		return string(out), err
	}
	ts := Targets(gateway, hostPort, macPort)
	// The listeners, from the docker host's own network: the container one
	// may take a moment to start.
	var control string
	for range 5 {
		if control, err = probe("host", Listeners(ts)); err == nil && allOpen(control, Listeners(ts)) {
			break
		}
		time.Sleep(time.Second)
	}
	out, err := probe(Network, ts)
	if err != nil {
		return failed("probe on %s (%s): %v", Network, image, err)
	}
	checks := Judge(ts, control, out)
	bridge, err := probe("bridge", Web())
	if err != nil {
		return failed("probe on the default bridge (%s): %v", image, err)
	}
	for _, c := range Judge(Web(), "", bridge) {
		c.What += ", from the default bridge (docker build)"
		checks = append(checks, c)
	}
	for _, c := range checks {
		got := "not reached"
		switch s := c.Status(); {
		case !c.Known:
			got = "no answer from the probe"
		case c.Reached:
			got = "reached"
		case s == Unverified && c.Listener:
			got = "not reached, but the listener did not answer on the docker host either"
		case s == Unverified:
			got = "not reached (nothing known to listen there)"
		}
		line(c.Status(), "%s %s:%d %s", c.What, c.Host, c.Port, got)
	}
	if !Passed(checks) {
		fmt.Fprintln(w, probeFix(goos, dockerContext, checks))
		return false
	}
	return true
}

func probeFix(goos, dockerContext string, checks []Check) string {
	if goos != "darwin" || dockerContext != "colima-factory" {
		return fix(goos)
	}
	var host string
	for _, c := range checks {
		if !c.blocksRun() {
			continue
		}
		if !c.Known || !c.Reach || net.ParseIP(c.Host) != nil {
			return fix(goos)
		}
		host = c.Host
	}
	if host == "" {
		return fix(goos)
	}
	return fmt.Sprintf(`
The IP check passed. Check whether the factory VM can resolve %[1]s.

  colima ssh --profile factory -- getent hosts %[1]s
  colima ssh --profile factory -- systemctl --no-pager status dnsmasq
  colima ssh --profile factory -- ip -4 addr show eth0

If dnsmasq tried to bind an old eth0 address, check for a pending
dnsmasq upgrade. Colima 0.10.3 can skip DNS setup in that case.
See https://github.com/abiosoft/colima/issues/1611`, host)
}

// allOpen reports whether the probe output shows every target reached.
func allOpen(output string, ts []Target) bool {
	for _, c := range Judge(ts, "", output) {
		if !c.Reached {
			return false
		}
	}
	return true
}

// listen starts a TCP listener on every address of the docker host, in a
// container on its network, and returns its port and how to stop it.
func (d Docker) listen(ctx context.Context) (int, func(), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // a free port, likely free on the docker host too
	if err != nil {
		return 0, nil, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	name := fmt.Sprintf("factory-doctor-%d", os.Getpid())
	stop := func() { _ = d.Remove(context.Background(), name) }
	if _, err := d.Output(ctx, "run", "--detach", "--rm", "--name", name, "--network", "host",
		"--entrypoint", "httpd", probeImage, "-f", "-p", strconv.Itoa(port)); err != nil {
		stop()
		return 0, nil, err
	}
	return port, stop, nil
}

// fix says how to set up a runtime that passes, on goos.
func fix(goos string) string {
	if goos == "darwin" {
		return `
Run agents in the factory's Colima profile, whose VM firewall keeps
containers off the Mac and the local network. If the profile is running,
wait for its jobs to finish and run "colima stop factory" first. Colima
reads the new settings at startup.

  mkdir -p ~/.factory/mirrors ~/.colima/factory
  factory doctor --colima-yaml > ~/.colima/factory/colima.yaml
  colima start factory
  docker context use colima-factory`
	}
	return `
Start docker, and run this script as root, now and at every boot:

` + string(factory.Firewall)
}
