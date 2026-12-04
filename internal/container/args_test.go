package container

import (
	"slices"
	"strings"
	"testing"
	"time"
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
	s := Step{RunID: "r1", Image: "img", Limits: Limits{CPUs: 1, Memory: "1g", PIDs: 256}, Deadline: 10 * time.Minute}
	head := func(suffix string, vol string) []string {
		return []string{"run", "--rm", "--name", "factory-r1-" + suffix, "--label", "factory.run=r1", "--network", "none",
			"--cpus", "1", "--memory", "1g", "--pids-limit", "256", "--mount", vol}
	}
	entry := []string{"--entrypoint", "timeout", "img", "-s", "KILL", "600", "sh", "-c"}
	ro := "type=volume,src=run-r1,dst=/work,readonly"
	seedHead := []string{"run", "--rm", "--name", "factory-r1-seed", "--label", "factory.run=r1", "--network", "none",
		"--cpus", "1", "--memory", "1g", "--pids-limit", "256", "--user", "0", "--mount", "type=volume,src=run-r1,dst=/work"}
	with := func(edit func(*Step)) Step { c := s; edit(&c); return c }
	type fn func() ([]string, error)
	for name, c := range map[string]struct {
		f    fn
		want []string
		err  string
	}{
		"clone": {
			f: func() ([]string, error) { return CloneArgs(s, "/m/repo.git", "bead/x", "main") },
			want: slices.Concat(head("clone", "type=volume,src=run-r1,dst=/work"),
				[]string{"--mount", "type=bind,src=/m/repo.git,dst=/mirror,readonly"},
				entry, []string{cloneScript, "sh", "bead/x", "main"}),
		},
		"clean": {
			f:    func() ([]string, error) { return CleanArgs(s) },
			want: slices.Concat(head("clean", ro), entry, []string{cleanScript, "sh"}),
		},
		"bundle": {
			f:    func() ([]string, error) { return BundleArgs(s, "bead/x", base) },
			want: slices.Concat(head("bundle", ro), entry, []string{bundleScript, "sh", "bead/x", base}),
		},
		"input": {
			f: func() ([]string, error) { return InputArgs(s, "brief.md") },
			want: slices.Concat([]string{"run", "--interactive"}, head("input", "type=volume,src=run-r1,dst=/work")[1:],
				entry, []string{inputScript, "sh", "brief.md"}),
		},
		"seed with a sign-in": {
			f: func() ([]string, error) { return SeedArgs(s, "factory-agy-gemini") },
			want: slices.Concat(seedHead,
				[]string{"--mount", "type=volume,src=factory-agy-gemini,dst=/auth,readonly"},
				entry, []string{seedScript, "sh"}),
		},
		"seed without": {
			f:    func() ([]string, error) { return SeedArgs(s, "") },
			want: slices.Concat(seedHead, entry, []string{seedScript, "sh"}),
		},
		"input in a folder":    {f: func() ([]string, error) { return InputArgs(s, "a/b") }, err: "file name"},
		"input up":             {f: func() ([]string, error) { return InputArgs(s, "..") }, err: "file name"},
		"input as option":      {f: func() ([]string, error) { return InputArgs(s, "-x") }, err: "file name"},
		"auth volume a mount":  {f: func() ([]string, error) { return SeedArgs(s, "v,dst=/x") }, err: "comma"},
		"clone without mirror": {f: func() ([]string, error) { return CloneArgs(s, "", "b", "main") }, err: "needs the mirror"},
		"relative mirror":      {f: func() ([]string, error) { return CloneArgs(s, "m", "b", "main") }, err: "not an absolute path"},
		"bad run id":           {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.RunID = "../x" })) }, err: "run id"},
		"image as option":      {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.Image = "--privileged" })) }, err: "an option"},
		"no limits":            {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.Limits = Limits{} })) }, err: "every limit"},
		"no deadline":          {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.Deadline = 0 })) }, err: "deadline"},
		"branch as option":     {f: func() ([]string, error) { return BundleArgs(s, "--all", base) }, err: "an option"},
		"branch as range":      {f: func() ([]string, error) { return BundleArgs(s, "main..x", base) }, err: "a range"},
		"named base":           {f: func() ([]string, error) { return BundleArgs(s, "b", "main") }, err: "not a commit id"},
		"short base":           {f: func() ([]string, error) { return BundleArgs(s, "b", "abc123") }, err: "not a commit id"},
		"merge": {
			f: func() ([]string, error) { return MergeArgs(s, "/m/repo.git", "main", base, "F A", "f@a") },
			want: slices.Concat(head("merge", "type=volume,src=run-r1,dst=/work"),
				[]string{"--mount", "type=bind,src=/m/repo.git,dst=/mirror,readonly"},
				entry, []string{mergeScript, "sh", base, "main", "F A", "f@a"}),
		},
		"merge a named base": {f: func() ([]string, error) { return MergeArgs(s, "/m", "main", "main", "a", "b") }, err: "not a commit id"},
		"merge base option":  {f: func() ([]string, error) { return MergeArgs(s, "/m", "-x", base, "a", "b") }, err: "an option"},
		"merge, no identity": {f: func() ([]string, error) { return MergeArgs(s, "/m", "main", base, " ", "b") }, err: "identity"},
		"merge, two lines":   {f: func() ([]string, error) { return MergeArgs(s, "/m", "main", base, "a", "b\nc") }, err: "identity"},
		"merge, no mirror":   {f: func() ([]string, error) { return MergeArgs(s, "", "main", base, "a", "b") }, err: "mirror"},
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
			RunID: "r1", Name: "factory-r1-agent-0123abcd", Image: "factory-default", Mirror: "/m/repo.git",
			Limits: Limits{CPUs: 2.5, Memory: "8g", PIDs: 4096},
			Cmd:    []string{"claude", "-p", "hi"},
		}
	}
	head := []string{"run", "--rm", "--init", "--name", "factory-r1-agent-0123abcd", "--label", "factory.run=r1",
		"--network", "factory-runs", "--cap-drop", "NET_RAW",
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
		"env, env file and a volume subpath": {
			edit: func(a *Agent) {
				a.Env = []string{"ANTHROPIC_API_KEY", "DISABLE_AUTOUPDATER"}
				a.EnvFile = "/runs/r1/env"
				a.Mounts = []SubpathMount{{Volume: "factory-auth", Subpath: "gemini", Target: "/home/agent/.gemini"}}
			},
			want: with(
				"--env", "ANTHROPIC_API_KEY", "--env", "DISABLE_AUTOUPDATER",
				"--env-file", "/runs/r1/env",
				"--mount", "type=volume,src=factory-auth,dst=/home/agent/.gemini,volume-subpath=gemini"),
		},
		"labelled with its home": {
			edit: func(a *Agent) { a.Home = "/Users/x/.factory" },
			want: slices.Concat(head[:7], []string{"--label", "factory.home=/Users/x/.factory"}, head[7:], tail),
		},
		"relative home":     {edit: func(a *Agent) { a.Home = "home" }, err: "not an absolute path"},
		"env value":         {edit: func(a *Agent) { a.Env = []string{"TOKEN=secret"} }, err: "a name only"},
		"comma in mount":    {edit: func(a *Agent) { a.Mounts = []SubpathMount{{Volume: "v", Subpath: "s", Target: "/x,readonly=false"}} }, err: "comma"},
		"no subpath":        {edit: func(a *Agent) { a.Mounts = []SubpathMount{{Volume: "v", Target: "/x"}} }, err: "mount subpath"},
		"relative target":   {edit: func(a *Agent) { a.Mounts = []SubpathMount{{Volume: "v", Subpath: "s", Target: "x"}} }, err: "not an absolute path"},
		"no limits":         {edit: func(a *Agent) { a.Limits = Limits{} }, err: "every limit"},
		"no memory limit":   {edit: func(a *Agent) { a.Limits.Memory = "" }, err: "memory"},
		"no command":        {edit: func(a *Agent) { a.Cmd = nil }, err: "no command"},
		"relative mirror":   {edit: func(a *Agent) { a.Mirror = "m" }, err: "not an absolute path"},
		"run id with slash": {edit: func(a *Agent) { a.RunID = "a/b" }, err: "run id"},
		"no name":           {edit: func(a *Agent) { a.Name = "" }, err: "not a name AgentName"},
		"another run's":     {edit: func(a *Agent) { a.Name = "factory-r2-agent-0123abcd" }, err: "not a name AgentName"},
		"the bare run name": {edit: func(a *Agent) { a.Name = "factory-r1" }, err: "not a name AgentName"},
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

func TestAgentName(t *testing.T) {
	a, b := AgentName("r1"), AgentName("r1")
	if a == b {
		t.Errorf("two starts got the same name %s", a)
	}
	for name, c := range map[string]struct {
		in   string
		want bool
	}{
		"made":              {in: a, want: true},
		"run id with dots":  {in: AgentName("plan-2026.12.04"), want: true},
		"compose container": {in: "factory-web-1"},
		"bare run name":     {in: "factory-r1"},
		"a step's":          {in: "factory-r1-seed"},
		"option":            {in: "--all"},
		"short suffix":      {in: "factory-r1-agent-0123"},
		"upper case suffix": {in: "factory-r1-agent-0123ABCD"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := IsAgentName(c.in); got != c.want {
				t.Errorf("IsAgentName(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

func TestNoCommits(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	for name, c := range map[string]struct {
		in   string
		want string
		ok   bool
	}{
		"no commits":   {in: "no commits " + sha + "\n", want: sha, ok: true},
		"a bundle":     {in: "# v2 git bundle\n" + sha + " refs/heads/b\n"},
		"no newline":   {in: "no commits " + sha},
		"not a commit": {in: "no commits HEAD\n"},
		"more after":   {in: "no commits " + sha + "\nx\n"},
		"empty":        {in: ""},
	} {
		t.Run(name, func(t *testing.T) {
			at, ok := NoCommits([]byte(c.in))
			if at != c.want || ok != c.ok {
				t.Errorf("NoCommits(%q) = %q, %v; want %q, %v", c.in, at, ok, c.want, c.ok)
			}
		})
	}
}

func TestParseClone(t *testing.T) {
	for name, c := range map[string]struct {
		in        string
		made, err bool
	}{
		"made":      {in: "made\n", made: true},
		"kept":      {in: "kept\n"},
		"empty":     {in: "", err: true},
		"two lines": {in: "kept\nmade\n", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			made, err := ParseClone([]byte(c.in))
			if (err != nil) != c.err || made != c.made {
				t.Errorf("ParseClone(%q) = %v, %v", c.in, made, err)
			}
		})
	}
}

func TestParseMerge(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
		err      bool
	}{
		"clean":     {in: "clean\n", want: MergeClean},
		"conflicts": {in: "conflicts\n", want: MergeConflicts},
		"uptodate":  {in: "uptodate\n", want: MergeUpToDate},
		"two lines": {in: "clean\nconflicts\n", err: true},
		"empty":     {in: "", err: true},
		"other":     {in: "Merge made by the 'ort' strategy.\n", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseMerge([]byte(c.in))
			if (err != nil) != c.err || got != c.want {
				t.Errorf("ParseMerge(%q) = %q, %v", c.in, got, err)
			}
		})
	}
}

func TestParseClean(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		want bool
		err  bool
	}{
		"clean":      {in: "true\n", want: true},
		"dirty":      {in: "false\n"},
		"no newline": {in: "true", err: true},
		"extra":      {in: "true\nfalse\n", err: true},
		"git error":  {in: "fatal: not a git repository\n", err: true},
		"empty":      {in: "", err: true},
		"json":       {in: `{"clean":true}`, err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseClean([]byte(c.in))
			if (err != nil) != c.err || got != c.want {
				t.Errorf("ParseClean(%q) = %v, %v", c.in, got, err)
			}
		})
	}
}
