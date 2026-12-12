package container

import (
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	factory "github.com/ericschaal/factory"
)

func TestJudge(t *testing.T) {
	web := Target{Host: "1.1.1.1", Port: 443, Reach: true}
	listener := Target{Host: "172.18.0.1", Port: 45000, Listener: true}
	blind := Target{Host: "192.168.1.1", Port: 80}
	ts := []Target{web, listener, blind}
	up := "open 172.18.0.1 45000\n"
	for name, c := range map[string]struct {
		control, out string
		want         []Status // web, listener, blind
		passed       bool
	}{
		"safe": {up, "open 1.1.1.1 443\nclosed 172.18.0.1 45000\nclosed 192.168.1.1 80\n",
			[]Status{OK, OK, Unverified}, true},
		"order free": {up, "closed 192.168.1.1 80\nopen 1.1.1.1 443\nclosed 172.18.0.1 45000\n",
			[]Status{OK, OK, Unverified}, true},
		"no internet": {up, "closed 1.1.1.1 443\nclosed 172.18.0.1 45000\nclosed 192.168.1.1 80\n",
			[]Status{Fail, OK, Unverified}, false},
		"host reachable": {up, "open 1.1.1.1 443\nopen 172.18.0.1 45000\nclosed 192.168.1.1 80\n",
			[]Status{OK, Fail, Unverified}, false},
		"lan reachable": {up, "open 1.1.1.1 443\nclosed 172.18.0.1 45000\nopen 192.168.1.1 80\n",
			[]Status{OK, OK, Fail}, false},
		"listener down": {"closed 172.18.0.1 45000\n", "open 1.1.1.1 443\nclosed 172.18.0.1 45000\nclosed 192.168.1.1 80\n",
			[]Status{OK, Unverified, Unverified}, false},
		"no control": {"", "open 1.1.1.1 443\nclosed 172.18.0.1 45000\nclosed 192.168.1.1 80\n",
			[]Status{OK, Unverified, Unverified}, false},
		"missing answer": {up, "open 1.1.1.1 443\nclosed 172.18.0.1 45000\n",
			[]Status{OK, OK, Fail}, false},
		"garbage ignored": {up, "open 1.1.1.1 443 extra\nopen 172.18.0.1 x\nwhat\nopen 1.1.1.1 443\nclosed 172.18.0.1 45000\nclosed 192.168.1.1 80",
			[]Status{OK, OK, Unverified}, true},
		"empty": {up, "", []Status{Fail, Fail, Fail}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got := Judge(ts, c.control, c.out)
			if len(got) != len(ts) {
				t.Fatalf("%d checks, want %d", len(got), len(ts))
			}
			for i, ch := range got {
				if ch.Status() != c.want[i] {
					t.Errorf("%s:%d status = %v, want %v (%+v)", ch.Host, ch.Port, ch.Status(), c.want[i], ch)
				}
			}
			if p := Passed(got); p != c.passed {
				t.Errorf("Passed = %v, want %v", p, c.passed)
			}
		})
	}
	if Passed(nil) {
		t.Error("Passed(nil) = true")
	}
}

func TestTargets(t *testing.T) {
	ts := Targets("172.18.0.1", 45000, 46000)
	hosts := map[string]bool{}
	var reach, listen []string
	for _, tg := range ts {
		hosts[tg.Host] = true
		if tg.Reach {
			reach = append(reach, tg.Host)
		}
		if tg.Listener {
			listen = append(listen, tg.Host+":"+strconv.Itoa(tg.Port))
		}
	}
	if !slices.Equal(reach, []string{"1.1.1.1", "github.com"}) {
		t.Errorf("reachable targets = %v, want the internet by address and by name", reach)
	}
	if !slices.Equal(listen, []string{"172.18.0.1:45000", ColimaHost + ":46000"}) {
		t.Errorf("listeners = %v", listen)
	}
	for _, h := range []string{"172.18.0.1", ColimaHost, "10.0.0.1", "172.16.0.1", "192.168.0.1"} {
		if !hosts[h] {
			t.Errorf("no target on %s", h)
		}
	}
	if got := len(Listeners(Targets("172.18.0.1", 45000, 0))); got != 1 {
		t.Errorf("without a Mac port: %d listeners, want 1", got)
	}
	script := ProbeScript(ts)
	if got := strings.Count(script, "nc -z"); got != len(ts) {
		t.Errorf("script tries %d targets, want %d", got, len(ts))
	}
}

func TestColimaProfile(t *testing.T) {
	var p struct {
		CPU       int    `yaml:"cpu"`
		Memory    int    `yaml:"memory"`
		VMType    string `yaml:"vmType"`
		MountType string `yaml:"mountType"`
		Runtime   string `yaml:"runtime"`
		Mounts    []struct {
			Location string `yaml:"location"`
			Writable bool   `yaml:"writable"`
		} `yaml:"mounts"`
		Provision []struct {
			Mode   string `yaml:"mode"`
			Script string `yaml:"script"`
		} `yaml:"provision"`
	}
	if err := yaml.Unmarshal(ColimaProfile(), &p); err != nil {
		t.Fatal(err)
	}
	if p.CPU != 8 || p.Memory != 16 {
		t.Errorf("cpu, memory = %d, %d GB; want 8, 16 GB", p.CPU, p.Memory)
	}
	if p.VMType != "vz" || p.MountType != "virtiofs" || p.Runtime != "docker" {
		t.Errorf("profile = %+v", p)
	}
	if len(p.Mounts) != 1 || p.Mounts[0].Location != "~/.factory/mirrors" || p.Mounts[0].Writable {
		t.Errorf("mounts = %+v, want only ~/.factory/mirrors, read-only", p.Mounts)
	}
	if len(p.Provision) != 1 || p.Provision[0].Mode != "system" || p.Provision[0].Script != string(factory.Firewall) {
		t.Errorf("provision = %+v, want the firewall script as a system step", p.Provision)
	}
}

func TestFirewall(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not on PATH")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(string(factory.Firewall))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
	rules := string(factory.Firewall)
	for _, want := range []string{
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10",
		`iptables -C DOCKER-USER -i "$i" -d "$n" -j REJECT 2>/dev/null || iptables -I DOCKER-USER -i "$i" -d "$n" -j REJECT`,
		`iptables -C INPUT -i "$i" -j REJECT 2>/dev/null || iptables -I INPUT -i "$i" -j REJECT`,
		`iptables -C INPUT -i "$i" -p "$p" --dport 53 -j ACCEPT 2>/dev/null || iptables -I INPUT -i "$i" -p "$p" --dport 53 -j ACCEPT`,
		"for i in 'br-+' docker0",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("firewall lacks %q", want)
		}
	}
}

func TestProbeFix(t *testing.T) {
	const byName = "open 1.1.1.1 443\nclosed github.com 443\n"
	checks := Judge(Web(), "", byName)
	checks = append(checks, Check{Known: true}) // nothing known to listen
	checks = append(checks, Judge(Web(), "", byName)...)
	if Passed(checks) {
		t.Fatal("doctor accepted a failed probe")
	}
	got := probeFix("darwin", "colima-factory", checks)
	if !strings.Contains(got, "colima ssh --profile factory -- getent hosts github.com") ||
		strings.Contains(got, "--colima-yaml") {
		t.Errorf("want VM lookup without replacing the profile, got %s", got)
	}
	if got := probeFix("darwin", "desktop-linux", checks); got != fix("darwin") {
		t.Errorf("want profile setup on a different context, got %s", got)
	}
	for name, other := range map[string]Check{
		"offline":             {Target: Target{Host: "1.1.1.1", Reach: true}, Known: true},
		"missing answer":      {Target: Target{Host: "github.com", Reach: true}},
		"unverified listener": {Target: Target{Listener: true}, Known: true},
		"LAN reachable":       {Target: Target{Host: "192.168.1.1"}, Known: true, Reached: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := probeFix("darwin", "colima-factory", append(checks, other)); got != fix("darwin") {
				t.Errorf("want profile setup on mixed failures, got %s", got)
			}
		})
	}
}

func TestFix(t *testing.T) {
	mac := fix("darwin")
	before, after, _ := strings.Cut(mac, "factory doctor --colima-yaml")
	if !strings.Contains(before, "colima stop factory") || !strings.Contains(after, "colima start factory") {
		t.Errorf("darwin fix: %s", mac)
	}
	if linux := fix("linux"); !strings.Contains(linux, "iptables -I DOCKER-USER") {
		t.Errorf("linux fix: %s", linux)
	}
}
