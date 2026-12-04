package container

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildArgs(t *testing.T) {
	for name, c := range map[string]struct {
		tag, dockerfile, ctx, target string
		args                         map[string]string
		want                         []string
		err                          string
	}{
		"default stage": {
			tag: "factory-default", dockerfile: "/b/Dockerfile", ctx: "/b", target: "default",
			want: []string{"build", "--quiet", "--tag", "factory-default", "--file", "/b/Dockerfile", "--target", "default", "/b"},
		},
		"args sorted": {
			tag: "r", dockerfile: "/r/.devcontainer/Dockerfile", ctx: "/r", args: map[string]string{"Z": "1", "A": "x y"},
			want: []string{"build", "--quiet", "--tag", "r", "--file", "/r/.devcontainer/Dockerfile", "--build-arg", "A=x y", "--build-arg", "Z=1", "/r"},
		},
		"relative context": {tag: "r", dockerfile: "/r/D", ctx: "r", err: "not an absolute path"},
		"tag as option":    {tag: "--push", dockerfile: "/r/D", ctx: "/r", err: "an option"},
		"bad arg name":     {tag: "r", dockerfile: "/r/D", ctx: "/r", args: map[string]string{"A=B": "c"}, err: "not a name"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := BuildArgs(c.tag, c.dockerfile, c.ctx, c.args, c.target)
			check(t, got, err, c.want, c.err)
		})
	}
}

// check compares a builder's result with want, or its error with errWant.
func check(t *testing.T, got []string, err error, want []string, errWant string) {
	t.Helper()
	if errWant != "" {
		if err == nil || !strings.Contains(err.Error(), errWant) {
			t.Fatalf("err = %v, want %q", err, errWant)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n  %q\nwant\n  %q", got, want)
	}
}

func TestStepArgs(t *testing.T) {
	base := strings.Repeat("ab", 20)
	type fn func() ([]string, error)
	for name, c := range map[string]struct {
		f    fn
		want []string
		err  string
	}{
		"clone": {
			f: func() ([]string, error) { return CloneArgs("img", "r1", "/m/repo.git", "bead/x", "main") },
			want: []string{"run", "--rm", "--name", "factory-r1-clone", "--network", "none",
				"--mount", "type=volume,src=run-r1,dst=/work",
				"--mount", "type=bind,src=/m/repo.git,dst=/mirror,readonly",
				"--entrypoint", "sh", "img", "-c", cloneScript, "sh", "bead/x", "main"},
		},
		"state": {
			f: func() ([]string, error) { return StateArgs("img", "r1", "bead/x", base) },
			want: []string{"run", "--rm", "--name", "factory-r1-state", "--network", "none",
				"--mount", "type=volume,src=run-r1,dst=/work,readonly",
				"--entrypoint", "sh", "img", "-c", stateScript, "sh", "bead/x", base},
		},
		"bundle": {
			f: func() ([]string, error) { return BundleArgs("img", "r1", "bead/x", base) },
			want: []string{"run", "--rm", "--name", "factory-r1-bundle", "--network", "none",
				"--mount", "type=volume,src=run-r1,dst=/work,readonly",
				"--entrypoint", "sh", "img", "-c", bundleScript, "sh", "bead/x", base},
		},
		"clone without mirror": {f: func() ([]string, error) { return CloneArgs("img", "r1", "", "b", "main") }, err: "needs the mirror"},
		"relative mirror":      {f: func() ([]string, error) { return CloneArgs("img", "r1", "m", "b", "main") }, err: "not an absolute path"},
		"bad run id":           {f: func() ([]string, error) { return StateArgs("img", "../x", "b", base) }, err: "run id"},
		"branch as option":     {f: func() ([]string, error) { return BundleArgs("img", "r1", "--all", base) }, err: "an option"},
		"branch as range":      {f: func() ([]string, error) { return BundleArgs("img", "r1", "main..x", base) }, err: "a range"},
		"named base":           {f: func() ([]string, error) { return StateArgs("img", "r1", "b", "main") }, err: "not a commit id"},
		"remote base":          {f: func() ([]string, error) { return BundleArgs("img", "r1", "b", "origin/main") }, err: "not a commit id"},
		"short base":           {f: func() ([]string, error) { return BundleArgs("img", "r1", "b", "abc123") }, err: "not a commit id"},
		"image as option":      {f: func() ([]string, error) { return StateArgs("--privileged", "r1", "b", base) }, err: "an option"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := c.f()
			check(t, got, err, c.want, c.err)
		})
	}
}

func TestAgentArgs(t *testing.T) {
	base := func() Agent {
		return Agent{
			RunID: "r1", Image: "factory-default", Mirror: "/m/repo.git",
			Limits: Limits{CPUs: 2.5, Memory: "8g", PIDs: 4096},
			Cmd:    []string{"claude", "-p", "hi"},
		}
	}
	head := []string{"run", "--rm", "--init", "--name", "factory-r1", "--network", "factory-runs",
		"--cpus", "2.5", "--memory", "8g", "--pids-limit", "4096",
		"--mount", "type=volume,src=run-r1,dst=/work",
		"--mount", "type=bind,src=/m/repo.git,dst=/mirror,readonly"}
	tail := []string{"--workdir", "/work/repo", "factory-default", "claude", "-p", "hi"}
	with := func(mid ...string) []string { return slices.Concat(head, mid, tail) }
	for name, c := range map[string]struct {
		edit func(*Agent)
		want []string
		err  string
	}{
		"minimal": {edit: func(*Agent) {}, want: with()},
		"brief, env, env file and a volume subpath": {
			edit: func(a *Agent) {
				a.Brief = "/runs/r1/brief"
				a.Env = []string{"ANTHROPIC_API_KEY", "DISABLE_AUTOUPDATER"}
				a.EnvFile = "/runs/r1/env"
				a.Mounts = []Mount{
					{Source: "factory-auth", Subpath: "gemini", Target: "/home/agent/.gemini"},
					{Source: "/Users/me/cache dir", Target: "/cache", Bind: true, ReadOnly: true},
				}
			},
			want: with(
				"--mount", "type=bind,src=/runs/r1/brief,dst=/brief,readonly",
				"--env", "ANTHROPIC_API_KEY", "--env", "DISABLE_AUTOUPDATER",
				"--env-file", "/runs/r1/env",
				"--mount", "type=volume,src=factory-auth,dst=/home/agent/.gemini,volume-subpath=gemini",
				"--mount", "type=bind,src=/Users/me/cache dir,dst=/cache,readonly"),
		},
		"env value":         {edit: func(a *Agent) { a.Env = []string{"TOKEN=secret"} }, err: "a name only"},
		"docker socket":     {edit: func(a *Agent) { a.Mounts = []Mount{{Source: "/var/run/docker.sock", Target: "/s", Bind: true}} }, err: "a socket"},
		"comma in mount":    {edit: func(a *Agent) { a.Mounts = []Mount{{Source: "v", Target: "/x,readonly=false"}} }, err: "comma"},
		"subpath on bind":   {edit: func(a *Agent) { a.Mounts = []Mount{{Source: "/a", Target: "/b", Subpath: "c", Bind: true}} }, err: "subpath is for volumes"},
		"relative target":   {edit: func(a *Agent) { a.Mounts = []Mount{{Source: "v", Target: "x"}} }, err: "not an absolute path"},
		"no limits":         {edit: func(a *Agent) { a.Limits = Limits{} }, err: "every limit"},
		"no memory limit":   {edit: func(a *Agent) { a.Limits.Memory = "" }, err: "memory"},
		"no command":        {edit: func(a *Agent) { a.Cmd = nil }, err: "no command"},
		"relative brief":    {edit: func(a *Agent) { a.Brief = "brief" }, err: "not an absolute path"},
		"run id with slash": {edit: func(a *Agent) { a.RunID = "a/b" }, err: "run id"},
	} {
		t.Run(name, func(t *testing.T) {
			a := base()
			c.edit(&a)
			got, err := AgentArgs(a)
			check(t, got, err, c.want, c.err)
			for _, bad := range []string{"--privileged", "--cap-add", "/var/run/docker.sock", "-t", "--tty"} {
				if slices.Contains(got, bad) {
					t.Errorf("args have %s", bad)
				}
			}
		})
	}
}

func TestParseState(t *testing.T) {
	sha := strings.Repeat("a1", 20)
	for name, c := range map[string]struct {
		in   string
		want State
		err  string
	}{
		"clean":         {in: `{"head":"` + sha + `","clean":true,"ahead":2}` + "\n", want: State{Head: sha, Clean: true, Ahead: 2}},
		"dirty":         {in: `{"head":"` + sha + `","clean":false,"ahead":0}`, want: State{Head: sha, Ahead: 0}},
		"sha256":        {in: `{"head":"` + sha + sha[:24] + `","clean":true,"ahead":1}`, want: State{Head: sha + sha[:24], Clean: true, Ahead: 1}},
		"short head":    {in: `{"head":"abc","clean":true,"ahead":1}`, err: "not a commit id"},
		"ref as head":   {in: `{"head":"refs/heads/x","clean":true,"ahead":1}`, err: "not a commit id"},
		"negative":      {in: `{"head":"` + sha + `","clean":true,"ahead":-1}`, err: "ahead -1"},
		"extra field":   {in: `{"head":"` + sha + `","clean":true,"ahead":1,"x":1}`, err: "unknown field"},
		"two values":    {in: `{"head":"` + sha + `","clean":true,"ahead":1} {}`, err: "more than one"},
		"not json":      {in: `fatal: not a git repository`, err: "invalid character"},
		"string number": {in: `{"head":"` + sha + `","clean":true,"ahead":"1"}`, err: "cannot unmarshal"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseState([]byte(c.in))
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}
