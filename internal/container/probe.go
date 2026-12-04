package container

import (
	"fmt"
	"strconv"
	"strings"
)

// Target is an address a probe container on the factory's network tries to
// open a TCP connection to.
type Target struct {
	Host  string
	Port  int
	Reach bool   // whether a run must reach it (true) or must not (false)
	What  string // what it stands for, for people
}

// ColimaHost is the Mac's address as Colima's VM sees it.
const ColimaHost = "192.168.5.2"

// Targets is what the probe tries: the internet, which runs need, and the
// network's gateway (the host, or Colima's VM), the Mac, and private and
// link-local addresses, which they must not reach.
func Targets(gateway string) []Target {
	ts := []Target{{Host: "1.1.1.1", Port: 443, Reach: true, What: "the internet"}}
	add := func(host, what string, ports ...int) {
		for _, p := range ports {
			ts = append(ts, Target{Host: host, Port: p, What: what})
		}
	}
	if gateway != "" {
		add(gateway, "the docker host (network gateway)", 22, 53, 80, 443, 2375)
	}
	add(ColimaHost, "the Mac (Colima's host address)", 22, 80, 443, 5000, 7000)
	add("10.0.0.1", "the local network", 22, 80, 443)
	add("172.16.0.1", "the local network", 22, 80, 443)
	add("192.168.0.1", "the local network", 22, 80, 443)
	add("192.168.1.1", "the local network", 22, 80, 443)
	add("169.254.169.254", "link-local (cloud metadata)", 80)
	return ts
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

// Check is a target and what the probe found.
type Check struct {
	Target
	Known   bool // the probe reported this target
	Reached bool
}

// OK reports whether the check passed: the probe reported it, and reached it
// exactly when a run must. Refused and timed out both count as not reached.
func (c Check) OK() bool { return c.Known && c.Reached == c.Reach }

// Judge reads the probe's output against the targets it tried.
func Judge(ts []Target, output string) []Check {
	seen := map[string]bool{} // "host port" to reached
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
	checks := make([]Check, len(ts))
	for i, t := range ts {
		reached, known := seen[t.Host+" "+strconv.Itoa(t.Port)]
		checks[i] = Check{Target: t, Known: known, Reached: reached}
	}
	return checks
}
