package container

import (
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	factory "github.com/ericschaal/factory"
)

func TestJudge(t *testing.T) {
	web := Target{Host: "1.1.1.1", Port: 443, Reach: true}
	host := Target{Host: "172.18.0.1", Port: 22}
	lan := Target{Host: "192.168.1.1", Port: 80}
	ts := []Target{web, host, lan}
	for name, c := range map[string]struct {
		out  string
		want []bool // OK for web, host, lan
	}{
		"safe":            {"open 1.1.1.1 443\nclosed 172.18.0.1 22\nclosed 192.168.1.1 80\n", []bool{true, true, true}},
		"order free":      {"closed 192.168.1.1 80\nopen 1.1.1.1 443\nclosed 172.18.0.1 22\n", []bool{true, true, true}},
		"no internet":     {"closed 1.1.1.1 443\nclosed 172.18.0.1 22\nclosed 192.168.1.1 80\n", []bool{false, true, true}},
		"host reachable":  {"open 1.1.1.1 443\nopen 172.18.0.1 22\nclosed 192.168.1.1 80\n", []bool{true, false, true}},
		"lan reachable":   {"open 1.1.1.1 443\nclosed 172.18.0.1 22\nopen 192.168.1.1 80\n", []bool{true, true, false}},
		"missing answer":  {"open 1.1.1.1 443\nclosed 172.18.0.1 22\n", []bool{true, true, false}},
		"garbage ignored": {"open 1.1.1.1 443 extra\nopen 172.18.0.1 x\nwhat\nopen 1.1.1.1 443\nclosed 172.18.0.1 22\nclosed 192.168.1.1 80", []bool{true, true, true}},
		"other port":      {"open 1.1.1.1 443\nopen 172.18.0.1 80\nclosed 172.18.0.1 22\nclosed 192.168.1.1 80\n", []bool{true, true, true}},
		"empty":           {"", []bool{false, false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			got := Judge(ts, c.out)
			if len(got) != len(ts) {
				t.Fatalf("%d checks, want %d", len(got), len(ts))
			}
			for i, ch := range got {
				if ch.OK() != c.want[i] {
					t.Errorf("%s:%d OK = %v, want %v (%+v)", ch.Host, ch.Port, ch.OK(), c.want[i], ch)
				}
			}
		})
	}
}

func TestTargets(t *testing.T) {
	ts := Targets("172.18.0.1")
	reach := 0
	hosts := map[string]bool{}
	for _, tg := range ts {
		if tg.Reach {
			reach++
		}
		hosts[tg.Host] = true
	}
	if reach != 1 || !ts[0].Reach {
		t.Errorf("want the internet alone reachable, first: %+v", ts)
	}
	for _, h := range []string{"172.18.0.1", ColimaHost, "10.0.0.1", "172.16.0.1", "192.168.0.1"} {
		if !hosts[h] {
			t.Errorf("no target on %s", h)
		}
	}
	script := ProbeScript(ts)
	if got := strings.Count(script, "nc -z"); got != len(ts) {
		t.Errorf("script tries %d targets, want %d", got, len(ts))
	}
}

func TestColimaProfile(t *testing.T) {
	var p struct {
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

func TestFix(t *testing.T) {
	if mac := fix("darwin"); !strings.Contains(mac, "colima start factory") {
		t.Errorf("darwin fix: %s", mac)
	}
	if linux := fix("linux"); !strings.Contains(linux, "iptables -I DOCKER-USER") {
		t.Errorf("linux fix: %s", linux)
	}
}
