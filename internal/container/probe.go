package container

import (
	"fmt"
	"strconv"
	"strings"
)

// Target is an address a probe container tries to open a TCP connection to.
type Target struct {
	Host  string
	Port  int
	Reach bool // whether a run must reach it (true) or must not (false)
	// Listener: the doctor listens there itself, so a run not reaching it
	// means it is blocked, not that nothing listens.
	Listener bool
	What     string // what it stands for, for people
}

// ColimaHost is the Mac's address as Colima's VM sees it.
const ColimaHost = "192.168.5.2"

// Targets is what the probe on the factory's network tries: the internet,
// by address and by name, which runs need; and the network's gateway (the
// docker host), the Mac and private and link-local addresses, which they
// must not reach. hostPort and macPort, when not 0, are where the doctor
// listens on the docker host (at the gateway) and on the Mac.
func Targets(gateway string, hostPort, macPort int) []Target {
	ts := Web()
	add := func(host, what string, listener bool, ports ...int) {
		for _, p := range ports {
			ts = append(ts, Target{Host: host, Port: p, Listener: listener, What: what})
		}
	}
	if hostPort > 0 {
		add(gateway, "the docker host (doctor's listener)", true, hostPort)
	}
	if macPort > 0 {
		add(ColimaHost, "the Mac (doctor's listener)", true, macPort)
	}
	add(gateway, "the docker host (network gateway)", false, 22, 80, 443, 2375)
	add(ColimaHost, "Colima's Mac address", false, 22, 5000, 7000)
	for _, h := range []string{"10.0.0.1", "172.16.0.1", "192.168.0.1", "192.168.1.1"} {
		add(h, "the local network", false, 22, 80, 443)
	}
	add("169.254.169.254", "link-local (cloud metadata)", false, 80)
	return ts
}

// Web is what a container must reach: the internet by address, and by name,
// which takes DNS.
func Web() []Target {
	return []Target{
		{Host: "1.1.1.1", Port: 443, Reach: true, What: "the internet"},
		{Host: "github.com", Port: 443, Reach: true, What: "the internet by name (DNS)"},
	}
}

// Listeners is the targets the doctor listens on.
func Listeners(ts []Target) []Target {
	var ls []Target
	for _, t := range ts {
		if t.Listener {
			ls = append(ls, t)
		}
	}
	return ls
}

// ProbeScript tries every target at once, with nc as busybox and Debian
// have it, and prints "open HOST PORT" or "closed HOST PORT" for each.
func ProbeScript(ts []Target) string {
	var b strings.Builder
	for _, t := range ts {
		fmt.Fprintf(&b, "(if nc -z -w 3 %s %d >/dev/null 2>&1; then echo open %s %d; else echo closed %s %d; fi) &\n",
			t.Host, t.Port, t.Host, t.Port, t.Host, t.Port)
	}
	b.WriteString("wait\n")
	return b.String()
}

// Status is a check's verdict.
type Status int

const (
	OK Status = iota
	Fail
	// Unverified: a run did not reach the target, but nothing showed that
	// anything listens there, so it proves nothing.
	Unverified
)

// Check is a target and what the probes found.
type Check struct {
	Target
	Known      bool // the probe reported this target
	Reached    bool // from the run's network
	ListenerUp bool // the doctor's listener answered from the docker host's own network
}

// Status judges the check. Refused and timed out both count as not reached.
func (c Check) Status() Status {
	switch {
	case !c.Known:
		return Fail
	case c.Reach:
		if c.Reached {
			return OK
		}
		return Fail
	case c.Reached:
		return Fail
	case c.Listener && c.ListenerUp:
		return OK
	}
	return Unverified
}

func (c Check) blocksRun() bool {
	s := c.Status()
	return s == Fail || (s == Unverified && c.Listener)
}

// Passed reports whether the runtime is safe by checks: nothing failed, and
// every listener check is verified.
func Passed(checks []Check) bool {
	for _, c := range checks {
		if c.blocksRun() {
			return false
		}
	}
	return len(checks) > 0
}

// Judge reads the probe's output from the run's network, and the control
// probe's from the docker host's own network (for listener targets), against
// the targets tried.
func Judge(ts []Target, control, output string) []Check {
	up, seen := parseProbe(control), parseProbe(output)
	checks := make([]Check, len(ts))
	for i, t := range ts {
		key := t.Host + " " + strconv.Itoa(t.Port)
		reached, known := seen[key]
		checks[i] = Check{Target: t, Known: known, Reached: reached, ListenerUp: up[key]}
	}
	return checks
}

// parseProbe maps "host port" to whether the probe reached it.
func parseProbe(output string) map[string]bool {
	seen := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || (f[0] != "open" && f[0] != "closed") {
			continue
		}
		if _, err := strconv.Atoi(f[2]); err != nil {
			continue
		}
		seen[f[1]+" "+f[2]] = f[0] == "open"
	}
	return seen
}
