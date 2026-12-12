package container

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
		"codex seed": {
			f: func() ([]string, error) { return CodexSeedArgs(s, "factory-codex-auth") },
			want: slices.Concat(seedHead,
				[]string{"--mount", "type=volume,src=factory-codex-auth,dst=/auth,readonly"},
				entry, []string{codexSeedScript, "sh", "/auth", "/work/codex-home", "agent:agent"}),
		},
		// The run volume read-only, the sign-in volume not.
		"codex save": {
			f: func() ([]string, error) { return CodexSaveArgs(s, "factory-codex-auth") },
			want: slices.Concat([]string{"run", "--rm", "--name", "factory-r1-save", "--label", "factory.run=r1", "--network", "none",
				"--cpus", "1", "--memory", "1g", "--pids-limit", "256", "--user", "0", "--mount", ro,
				"--mount", "type=volume,src=factory-codex-auth,dst=/auth"},
				entry, []string{codexSaveScript, "sh", "/work/codex-home", "/auth"}),
		},
		"codex seed, no volume":      {f: func() ([]string, error) { return CodexSeedArgs(s, "") }, err: "auth volume"},
		"codex save, no volume":      {f: func() ([]string, error) { return CodexSaveArgs(s, "") }, err: "auth volume"},
		"codex save, volume a mount": {f: func() ([]string, error) { return CodexSaveArgs(s, "v,dst=/x") }, err: "comma"},
		"input in a folder":          {f: func() ([]string, error) { return InputArgs(s, "a/b") }, err: "file name"},
		"input up":                   {f: func() ([]string, error) { return InputArgs(s, "..") }, err: "file name"},
		"input as option":            {f: func() ([]string, error) { return InputArgs(s, "-x") }, err: "file name"},
		"auth volume a mount":        {f: func() ([]string, error) { return SeedArgs(s, "v,dst=/x") }, err: "comma"},
		"clone without mirror":       {f: func() ([]string, error) { return CloneArgs(s, "", "b", "main") }, err: "needs the mirror"},
		"relative mirror":            {f: func() ([]string, error) { return CloneArgs(s, "m", "b", "main") }, err: "not an absolute path"},
		"bad run id":                 {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.RunID = "../x" })) }, err: "run id"},
		"image as option":            {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.Image = "--privileged" })) }, err: "an option"},
		"no limits":                  {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.Limits = Limits{} })) }, err: "every limit"},
		"no deadline":                {f: func() ([]string, error) { return CleanArgs(with(func(s *Step) { s.Deadline = 0 })) }, err: "deadline"},
		"branch as option":           {f: func() ([]string, error) { return BundleArgs(s, "--all", base) }, err: "an option"},
		"branch as range":            {f: func() ([]string, error) { return BundleArgs(s, "main..x", base) }, err: "a range"},
		"named base":                 {f: func() ([]string, error) { return BundleArgs(s, "b", "main") }, err: "not a commit id"},
		"short base":                 {f: func() ([]string, error) { return BundleArgs(s, "b", "abc123") }, err: "not a commit id"},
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
		"env, a volume subpath and a read-only volume": {
			edit: func(a *Agent) {
				a.Env = []string{"ANTHROPIC_API_KEY", "DISABLE_AUTOUPDATER"}
				a.Mounts = []SubpathMount{{Volume: "factory-auth", Subpath: "gemini", Target: "/home/agent/.gemini"},
					{Volume: "claude-auth", Target: "/factory/claude-auth", ReadOnly: true}}
			},
			want: with(
				"--env", "ANTHROPIC_API_KEY", "--env", "DISABLE_AUTOUPDATER",
				"--mount", "type=volume,src=factory-auth,dst=/home/agent/.gemini,volume-subpath=gemini",
				"--mount", "type=volume,src=claude-auth,dst=/factory/claude-auth,readonly"),
		},
		"labelled with its home": {
			edit: func(a *Agent) { a.Home = "/Users/x/.factory" },
			want: slices.Concat(head[:7], []string{"--label", "factory.home=/Users/x/.factory"}, head[7:], tail),
		},
		"relative home":     {edit: func(a *Agent) { a.Home = "home" }, err: "not an absolute path"},
		"env value":         {edit: func(a *Agent) { a.Env = []string{"TOKEN=secret"} }, err: "a name only"},
		"comma in mount":    {edit: func(a *Agent) { a.Mounts = []SubpathMount{{Volume: "v", Subpath: "s", Target: "/x,readonly=false"}} }, err: "comma"},
		"bad subpath":       {edit: func(a *Agent) { a.Mounts = []SubpathMount{{Volume: "v", Subpath: "a,b", Target: "/x"}} }, err: "mount subpath"},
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

// signIn is a Codex auth.json holding the refresh token token, refreshed at
// refreshed.
func signIn(token, refreshed string) string {
	return fmt.Sprintf(`{"auth_mode":"chatgpt","tokens":{"access_token":"a","refresh_token":%q},"last_refresh":%q}`, token, refreshed)
}

// codexScript runs a codex step's script as the step does, on folders of the
// test's, and returns what it printed.
func codexScript(t *testing.T, script string, params ...string) (string, error) {
	t.Helper()
	for _, tool := range []string{"sh", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	out, err := exec.Command("sh", append([]string{"-c", script, "sh"}, params...)...).CombinedOutput()
	return string(out), err
}

// writeSignIn puts body in dir/auth.json unless it is "", and returns the file.
func writeSignIn(t *testing.T, dir, body string) string {
	t.Helper()
	file := filepath.Join(dir, "auth.json")
	if body != "" {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

// The save step replaces the volume's sign-in only with one the run
// refreshed later, and never with a file that is no sign-in.
func TestCodexSaveScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the save script calls GNU stat -c, which only the Linux container has")
	}
	const then, later = "2026-12-01T10:00:00Z", "2026-12-08T09:30:00.123456789Z"
	volume := signIn("old", then)
	ahead := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	for name, c := range map[string]struct {
		run, volume string
		saved       bool
	}{
		"newer":                     {run: signIn("new", later), volume: volume, saved: true},
		"newer by a fraction":       {run: signIn("new", "2026-12-01T10:00:01.5Z"), volume: volume, saved: true},
		"newer, offset written":     {run: signIn("new", "2026-12-08T09:30:00+00:00"), volume: volume, saved: true},
		"older":                     {run: signIn("stale", then), volume: signIn("old", later)},
		"same":                      {run: signIn("same", then), volume: volume},
		"same second":               {run: signIn("same", "2026-12-01T10:00:00.9Z"), volume: volume},
		"missing in the run":        {volume: volume},
		"missing in the volume":     {run: signIn("new", later)},
		"ahead of the clock":        {run: signIn("new", ahead), volume: volume},
		"no refresh token":          {run: `{"auth_mode":"chatgpt","tokens":{"refresh_token":""},"last_refresh":"` + later + `"}`, volume: volume},
		"an API key":                {run: `{"auth_mode":"apikey","OPENAI_API_KEY":"k"}`, volume: volume},
		"no date":                   {run: `{"tokens":{"refresh_token":"new"}}`, volume: volume},
		"not a date":                {run: signIn("new", "9999"), volume: volume},
		"not JSON":                  {run: "half a fi", volume: volume},
		"two documents":             {run: signIn("new", later) + signIn("new", later), volume: volume},
		"volume's is not a sign-in": {run: signIn("new", later), volume: "{}"},
	} {
		t.Run(name, func(t *testing.T) {
			home, auth := t.TempDir(), t.TempDir()
			writeSignIn(t, home, c.run)
			file := writeSignIn(t, auth, c.volume)
			if c.volume != "" {
				if err := os.Chmod(file, 0o640); err != nil {
					t.Fatal(err)
				}
			}
			out, err := codexScript(t, codexSaveScript, home, auth)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			saved, err := ParseCodexSave([]byte(out))
			if err != nil || saved != c.saved {
				t.Fatalf("saved = %v, %v, want %v", saved, err, c.saved)
			}
			want := c.volume
			if c.saved {
				want = c.run
			}
			got, err := os.ReadFile(file)
			if want == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("the volume got a sign-in: %q, %v", got, err)
				}
			} else if err != nil || string(got) != want {
				t.Fatalf("the volume holds %q, %v; want %q", got, err, want)
			}
			if c.saved {
				if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
					t.Errorf("the sign-in's mode: %v, %v; want the old file's", fi.Mode(), err)
				}
			}
			if left, _ := os.ReadDir(auth); len(left) > 1 || (want == "" && len(left) > 0) {
				t.Errorf("the step left files in the volume: %v", left)
			}
		})
	}
	t.Run("a link in the run", func(t *testing.T) {
		home, auth, other := t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.Symlink(writeSignIn(t, other, signIn("new", later)), filepath.Join(home, "auth.json")); err != nil {
			t.Fatal(err)
		}
		file := writeSignIn(t, auth, volume)
		out, err := codexScript(t, codexSaveScript, home, auth)
		if got, _ := os.ReadFile(file); err != nil || out != "kept\n" || string(got) != volume {
			t.Errorf("save = %q, %v; the volume holds %q", out, err, got)
		}
	})
}

// The seed step copies the volume's sign-in into Codex's home, except over
// one the run refreshed later, and fails when the volume has none.
func TestCodexSeedScript(t *testing.T) {
	const then, later = "2026-12-01T10:00:00Z", "2026-12-08T09:30:00.5Z"
	owner := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	for name, c := range map[string]struct {
		run, volume string
		want        string // the home's sign-in after the seed
		err         string
	}{
		"new home":                 {volume: signIn("v", then), want: signIn("v", then)},
		"a new sign-in":            {run: signIn("r", then), volume: signIn("v", later), want: signIn("v", later)},
		"same":                     {run: signIn("r", then), volume: signIn("v", then), want: signIn("v", then)},
		"the run refreshed":        {run: signIn("r", later), volume: signIn("v", then), want: signIn("r", later)},
		"the run's is no sign-in":  {run: "{}", volume: signIn("v", then), want: signIn("v", then)},
		"no sign-in in the volume": {run: signIn("r", later), err: "sign in with factory login codex"},
	} {
		t.Run(name, func(t *testing.T) {
			auth, home := t.TempDir(), filepath.Join(t.TempDir(), "codex-home")
			writeSignIn(t, auth, c.volume)
			if c.run != "" {
				if err := os.Mkdir(home, 0o755); err != nil {
					t.Fatal(err)
				}
				writeSignIn(t, home, c.run)
				if err := os.WriteFile(filepath.Join(home, "thread"), []byte("t1"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, err := codexScript(t, codexSeedScript, auth, home, owner)
			if c.err != "" {
				if err == nil || !strings.Contains(out, c.err) {
					t.Fatalf("seed = %q, %v; want %q", out, err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			file := filepath.Join(home, "auth.json")
			if got, err := os.ReadFile(file); err != nil || string(got) != c.want {
				t.Errorf("the home's sign-in is %q, %v; want %q", got, err, c.want)
			}
			if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("the sign-in's mode: %v, %v", fi.Mode(), err)
			}
			if c.run != "" {
				if got, _ := os.ReadFile(filepath.Join(home, "thread")); string(got) != "t1" {
					t.Error("the seed lost the home's thread")
				}
			}
		})
	}
}

// afterReview runs the review once, keeps its report, and runs the command
// after it; a failed review or one with no report stops the run.
func TestAfterReview(t *testing.T) {
	for _, tool := range []string{"sh", "bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	run := func(t *testing.T, report string, review []string, filter string) (string, error) {
		t.Helper()
		args := afterReview(report, review, filter, "sh", "-c", `echo "main sees: $(cat "$0")"`, report)
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		return string(out), err
	}
	cases := []struct {
		name    string
		before  string // the report already there
		draft   string
		review  string // the review's shell
		filter  string
		want    string // in the output
		wantErr bool
		report  string // the report after the run
	}{
		{name: "writes its own report", review: `printf progress; echo found > "$F"`, want: "progress\n" + ReviewReady + "\nmain sees: found", report: "found\n"},
		{name: "last JSON result", review: `echo '{"type":"init"}'; echo '{"type": "result","r":"x"}'; echo '{"type":"other"}'`,
			filter: `last(inputs | select(.type == "result")) | .r`, want: "main sees: x", report: "x\n"},
		{name: "kept from an earlier start", before: "earlier\n", review: `echo ran; exit 9`, want: "main sees: earlier", report: "earlier\n"},
		{name: "whitespace is not a report", review: `echo "   " > "$F"`, want: "left no report", wantErr: true},
		{name: "unfinished draft is not reused", draft: "cut off", review: `echo nothing`, want: "left no report", wantErr: true},
		{name: "failed review", review: `echo partial > "$F"; echo boom >&2; exit 3`, want: "boom", wantErr: true},
		{name: "failed stream", review: `echo '{"r":"partial"}'; exit 3`, filter: `inputs.r`, want: "partial", wantErr: true},
		{name: "no report", review: `echo nothing`, want: "left no report", wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The report's folder may not be there yet: a run with no
			// inputs has none.
			report := filepath.Join(t.TempDir(), "in", "review-report")
			for path, content := range map[string]string{report: c.before, report + ".part": c.draft} {
				if content == "" {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("F", report+".part")
			out, err := run(t, report, []string{"sh", "-c", c.review}, c.filter)
			if (err != nil) != c.wantErr {
				t.Fatalf("err %v, want error %v\n%s", err, c.wantErr, out)
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("output %q, want it to hold %q", out, c.want)
			}
			if !strings.HasPrefix(out, ReviewStarted+"\n") || strings.Contains(out, "\n"+ReviewReady+"\n") == c.wantErr {
				t.Errorf("wrong review boundaries in %q", out)
			}
			b, _ := os.ReadFile(report)
			if string(b) != c.report {
				t.Errorf("report %q, want %q", b, c.report)
			}
			if strings.Contains(out, "main sees") == c.wantErr {
				t.Errorf("the command ran: %v, want %v", !c.wantErr, c.wantErr)
			}
		})
	}
}

func TestResumeAfterReview(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	for name, c := range map[string]struct {
		report  string // "" for none
		want    string
		wantErr bool
	}{
		"report there": {report: "found\n", want: "resumed"},
		"blank report": {report: " \n", want: NoReviewToResume, wantErr: true},
		"no report":    {want: NoReviewToResume, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "review-report")
			if c.report != "" {
				if err := os.WriteFile(report, []byte(c.report), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			args := resumeAfterReview(report, "echo", "resumed")
			out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
			if (err != nil) != c.wantErr || !strings.Contains(string(out), c.want) {
				t.Errorf("output %q, error %v; want %q, error %v", out, err, c.want, c.wantErr)
			}
		})
	}
}
