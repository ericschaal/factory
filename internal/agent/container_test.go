package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

func testContainer() *Container {
	return &Container{Image: "factory-default", RunID: "r1", Mirror: "/m/repo.git",
		Limits: container.Limits{CPUs: 2, Memory: "8g", PIDs: 4096}, ClaudeAuth: "claude-auth"}
}

const testName = "factory-r1-agent-0123abcd"

// dockerHead is the start of every agent container's command line for
// testContainer named testName, before its env.
var dockerHead = []string{"run", "--rm", "--init", "--name", testName, "--label", "factory.run=r1",
	"--network", "factory-runs", "--cap-drop", "NET_RAW",
	"--cpus", "2", "--memory", "8g", "--pids-limit", "4096",
	"--mount", "type=volume,src=run-r1,dst=/work",
	"--mount", "type=bind,src=/m/repo.git,dst=/mirror,readonly"}

func TestClaudeContainerArgs(t *testing.T) {
	base := Spec{Model: "claude-haiku-5-5", Prompt: "/work/.factory/brief.md", SessionID: "s1", Container: testContainer(),
		// None of these reach the container.
		Dir: "/host/wt", AddDirs: []string{"/host/run"}, PluginDir: "/host/plugin",
		AllowedTools: []string{"Bash(go test:*)"}, DisallowedTools: []string{"Bash(git push:*)"}}
	env := []string{"--env", "CLAUDE_CONFIG_DIR", "--mount", "type=volume,src=claude-auth,dst=/factory/claude-auth,readonly", "--workdir", "/work/repo", "factory-default"}
	claude := []string{"sh", "-c", `CLAUDE_CODE_OAUTH_TOKEN="$(cat /factory/claude-auth/token)" && export CLAUDE_CODE_OAUTH_TOKEN && exec "$@"`, "sh", "claude", "-p", "--model", "claude-haiku-5-5", "--output-format", "stream-json", "--verbose"}
	for name, c := range map[string]struct {
		edit func(*Spec)
		want []string
	}{
		"new session": {
			edit: func(*Spec) {},
			want: slices.Concat(dockerHead, env, claude, []string{"--session-id", "s1", "--plugin-dir", "/factory/plugin",
				"--permission-mode", "bypassPermissions", "--", "/work/.factory/brief.md"}),
		},
		"resume": {
			edit: func(s *Spec) { s.Resume, s.Prompt = true, "Fix the result." },
			want: slices.Concat(dockerHead, env, claude, []string{"--resume", "s1", "--plugin-dir", "/factory/plugin",
				"--permission-mode", "bypassPermissions", "--", "Fix the result."}),
		},
		"skill, schema, turns, system prompt and env": {
			edit: func(s *Spec) {
				s.Skill, s.JSONSchema, s.MaxTurns, s.SystemPrompt = "implement-bead", `{"type":"object"}`, 50, "Be brief."
				s.Env = []string{"FACTORY_RUN=r1"}
			},
			want: slices.Concat(dockerHead,
				[]string{"--env", "CLAUDE_CONFIG_DIR", "--env", "FACTORY_RUN"}, env[2:], claude,
				[]string{"--session-id", "s1", "--plugin-dir", "/factory/plugin", "--json-schema", `{"type":"object"}`, "--max-turns", "50",
					"--permission-mode", "bypassPermissions", "--append-system-prompt", "Be brief.",
					"--", "/factory:implement-bead /work/.factory/brief.md"}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := base
			c.edit(&s)
			got, err := (&Claude{}).ContainerArgs(s, testName)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got\n  %q\nwant\n  %q", got, c.want)
			}
		})
	}
}

func TestAgyContainerArgs(t *testing.T) {
	ctr := testContainer()
	ctr.ClaudeAuth = ""
	base := Spec{Model: "gemini-4-carbon-low", SessionID: "c1", Container: ctr, Dir: "/host/wt", AddDirs: []string{"/host/run"}}
	env := []string{"--env", "AGY_CLI_DISABLE_AUTO_UPDATE",
		"--mount", "type=volume,src=run-r1,dst=/home/agent/.gemini,volume-subpath=agy-home",
		"--workdir", "/work/repo", "factory-default",
		"agy", "--output-format", "stream-json", "--model", "gemini-4-carbon-low", "--add-dir", "/work/repo", "--dangerously-skip-permissions"}
	for name, c := range map[string]struct {
		edit func(*Spec)
		want []string
	}{
		"new":    {edit: func(*Spec) {}, want: slices.Concat(dockerHead, env, []string{"-p=go"})},
		"resume": {edit: func(s *Spec) { s.Resume = true }, want: slices.Concat(dockerHead, env, []string{"--conversation", "c1", "-p=go"})},
		"schema": {
			edit: func(s *Spec) { s.JSONSchema = `{"type":"object"}` },
			want: slices.Concat(dockerHead, env, []string{"--json-schema", `{"type":"object"}`, "-p=go"}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := base
			c.edit(&s)
			got, err := (&Agy{}).ContainerArgs(s, testName, "go")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got\n  %q\nwant\n  %q", got, c.want)
			}
		})
	}
}

// A codex run in a container has every permission, Codex's home from the run
// volume, the skill as the image has it and the strict schema where the
// run's inputs are delivered.
func TestCodexContainerArgs(t *testing.T) {
	plugin := t.TempDir()
	dir := filepath.Join(plugin, "skills", "implement-bead")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: implement-bead\ndescription: D.\n---\n\nDo it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctr := testContainer()
	ctr.ClaudeAuth = ""
	base := Spec{Model: "gpt-5.5-codex", Prompt: "go", SessionID: "t1", Container: ctr, LogPath: "/host/runs/r1.log",
		// None of these reach the container.
		Dir: "/host/wt", AddDirs: []string{"/host/run"}, PluginDir: plugin}
	env := []string{"--env", "CODEX_HOME",
		"--mount", "type=volume,src=run-r1,dst=/home/agent/.codex,volume-subpath=codex-home",
		"--workdir", "/work/repo", "factory-default",
		"codex", "exec", "--json", "-m", "gpt-5.5-codex", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "-C", "/work/repo",
		"--disable", "plugins", "--disable", "apps", "-c", "allow_login_shell=false"}
	for name, c := range map[string]struct {
		edit func(*Spec)
		want []string
	}{
		"new":    {edit: func(*Spec) {}, want: slices.Concat(dockerHead, env, []string{"--", ContainerNote + "\n\ngo"})},
		"resume": {edit: func(s *Spec) { s.Resume = true }, want: slices.Concat(dockerHead, env, []string{"resume", "t1", "--", ContainerNote + "\n\ngo"})},
		"schema": {
			edit: func(s *Spec) { s.JSONSchema = `{"type":"object"}` },
			want: slices.Concat(dockerHead, env, []string{"--output-schema", "/work/.factory/r1.schema.json", "--", ContainerNote + "\n\ngo"}),
		},
		"skill and system prompt": {
			edit: func(s *Spec) {
				s.Skill, s.Prompt, s.SystemPrompt = "implement-bead", "/work/.factory/brief.md", "Be brief."
			},
			want: slices.Concat(dockerHead, env, []string{"--", "Be brief.\n\n" + ContainerNote +
				"\n\nBase directory for this skill: /factory/plugin/skills/implement-bead\n\nDo it.\n\nARGUMENTS: /work/.factory/brief.md"}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := base
			c.edit(&s)
			got, err := (&Codex{}).ContainerArgs(s, testName)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got\n  %q\nwant\n  %q", got, c.want)
			}
		})
	}
}

// A codex run seeds Codex's home, delivers its strict schema with its
// inputs, and, when it exits, killed here, saves the sign-in back; the
// caller's Container is left as it was.
func TestCodexRunSeedsAndSaves(t *testing.T) {
	calls, envFile := standInDocker(t)
	dir := t.TempDir()
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte("the brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctr := testContainer()
	ctr.ClaudeAuth, ctr.CodexAuth, ctr.Inputs = "", "factory-codex-auth", []string{brief}
	logPath := filepath.Join(dir, "run.log")
	r, err := (&Codex{}).Start(context.Background(), Spec{Model: "m", Prompt: "go", JSONSchema: `{"type":"object","properties":{"a":{"type":"string"}}}`,
		Container: ctr, LogPath: logPath})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(envFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent never started")
		}
	}
	r.Kill()
	if !r.Wait().Killed {
		t.Error("the run is not marked killed")
	}
	got := readLines(t, calls)
	want := []string{
		"volume inspect --format {{.Name}} run-r1",
		"volume inspect --format {{.Name}} factory-codex-auth",
		"run --rm --name factory-r1-seed ",
		"run --interactive --rm --name factory-r1-input ",
		"run --interactive --rm --name factory-r1-input ",
		"run --rm --init --name factory-r1-agent-",
		"rm --force factory-r1-agent-",
		"volume inspect --format {{.Name}} factory-codex-auth",
		"run --rm --name factory-r1-save ",
	}
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = strings.HasPrefix(got[i], want[i])
	}
	if !ok {
		t.Errorf("docker calls:\n%s\nwant them to start:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if b, err := os.ReadFile(schemaPath(logPath)); err != nil || !strings.Contains(string(b), `"additionalProperties":false`) {
		t.Errorf("the strict schema: %s, %v", b, err)
	}
	if !slices.Contains(readLines(t, envFile), "CODEX_HOME=/home/agent/.codex") {
		t.Error("the docker CLI lacks CODEX_HOME")
	}
	if !slices.Equal(ctr.Inputs, []string{brief}) {
		t.Errorf("Start changed the caller's inputs: %q", ctr.Inputs)
	}
}

// An agy run in a container is told the skills' paths in the image.
func TestAgyPromptInContainer(t *testing.T) {
	plugin := t.TempDir()
	for _, skill := range []string{"implement-bead", "review-pr"} {
		dir := filepath.Join(plugin, "skills", skill)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+skill+"\ndescription: D.\n---\n\nDo it.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := agyPromptAt(Spec{PluginDir: plugin, Skill: "implement-bead", Prompt: "/work/.factory/brief.md"}, container.PluginDir)
	if err != nil {
		t.Fatal(err)
	}
	want := "Base directory for this skill: /factory/plugin/skills/implement-bead\n\nDo it.\n\n" +
		"Other skills you can use: when one fits, read its SKILL.md and follow it.\n" +
		"- review-pr (/factory/plugin/skills/review-pr/SKILL.md): D.\n\n" +
		"ARGUMENTS: /work/.factory/brief.md"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestContained(t *testing.T) {
	for name, c := range map[string]struct {
		s    Spec
		want bool
	}{
		"host":                 {s: Spec{}},
		"container":            {s: Spec{Container: testContainer()}, want: true},
		"confined stays on it": {s: Spec{Container: testContainer(), Confined: true}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := contained(c.s); got != c.want {
				t.Errorf("contained = %v, want %v", got, c.want)
			}
		})
	}
}

// standInDocker puts a docker on PATH that records each call's arguments in
// the file it returns, and its environment in env (whole once it exists) when
// it starts an agent, which then runs until it is signalled. rm prints the
// name it was given, as docker does for a container it removed, except for
// runs named for what goes otherwise: gone (no container), nosuch (docker's
// error for a missing container) and down (docker cannot be reached).
// Volumes named with "missing" do not exist.
func standInDocker(t *testing.T) (calls, env string) {
	t.Helper()
	dir := t.TempDir()
	calls, env = filepath.Join(dir, "calls"), filepath.Join(dir, "env")
	script := `#!/bin/sh
line=$(echo "$*" | tr '\n' ' ' | sed 's/ $//')
printf '%s\n' "$line" >> ` + calls + `
case "$1" in
volume)
  case "$*" in *missing*) echo "Error response from daemon: get x: no such volume" >&2; exit 1 ;; esac ;;
rm)
  case "$3" in
  factory-gone-*) ;;
  factory-nosuch-*) echo "Error response from daemon: No such container: $3" >&2; exit 1 ;;
  factory-down-*) echo "Cannot connect to the Docker daemon. Is the docker daemon running?" >&2; exit 1 ;;
  *) echo "$3" ;;
  esac ;;
run)
  case " $* " in *" --init "*) env > ` + env + `.$$ && mv ` + env + `.$$ ` + env + `; sleep 30 & wait; exit 0 ;; esac
  [ "$2" = --interactive ] && cat > /dev/null
  ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls, env
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// Kill stops a container run's docker CLI and removes its container; the
// CLI ran with only docker's environment and the values the container is
// passed by name.
func TestKillRemovesTheContainer(t *testing.T) {
	calls, envFile := standInDocker(t)
	// A token of the lead's that must stay behind.
	t.Setenv("GH_TOKEN", "secret")
	dir := t.TempDir()
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte("the brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctr := testContainer()
	ctr.Inputs = []string{brief}
	pidPath := filepath.Join(dir, "run.pid")
	r, err := (&Claude{}).Start(context.Background(), Spec{Model: "m", Prompt: "/work/.factory/brief.md", Container: ctr,
		LogPath: filepath.Join(dir, "run.log"), PIDPath: pidPath})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(envFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent never started")
		}
	}
	lines := readLines(t, pidPath)
	if len(lines) != 3 || lines[1] != "docker" || !container.IsAgentName(lines[2]) || !strings.HasPrefix(lines[2], "factory-r1-agent-") {
		t.Fatalf("pid file %q, want the pid, docker and an agent container of r1", lines)
	}
	name := lines[2]
	r.Kill()
	result := r.Wait()
	if !result.Killed {
		t.Error("the run is not marked killed")
	}
	got := readLines(t, calls)
	rms := 0
	for _, c := range got {
		if c == "rm --force "+name {
			rms++
		}
	}
	// The run's exit removes the container; Kill does not again.
	// Before it, the run's volume and the sign-in volume are looked for.
	if len(got) != 5 || got[0] != "volume inspect --format {{.Name}} run-r1" ||
		got[1] != "volume inspect --format {{.Name}} claude-auth" ||
		!strings.HasPrefix(got[2], "run --interactive --rm --name factory-r1-input ") ||
		!strings.HasPrefix(got[3], "run --rm --init --name "+name+" --label factory.run=r1 ") || rms != 1 ||
		strings.Contains(got[3], "GH_TOKEN") {
		t.Errorf("docker calls:\n%s", strings.Join(got, "\n"))
	}
	if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pid file after kill: %v, run error: %v, log: %q", err, result.Err, readLines(t, filepath.Join(dir, "run.log")))
	}
	env := readLines(t, envFile)
	if !slices.Contains(env, "CLAUDE_CONFIG_DIR=/work/.claude-config") {
		t.Errorf("the docker CLI lacks CLAUDE_CONFIG_DIR: %q", env)
	}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "PATH", "HOME", "CLAUDE_CONFIG_DIR", "PWD", "SHLVL", "_", "OLDPWD":
		default:
			if !strings.HasPrefix(k, "DOCKER_") {
				t.Errorf("the docker CLI got %s from the dispatcher", k)
			}
		}
	}
}

// Start refuses a container run before it starts anything that would make
// a volume: without the run's volume, with an agy sign-in volume that does
// not exist, or with two inputs that would land on one file.
func TestStartRefuses(t *testing.T) {
	calls, _ := standInDocker(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a", "brief.md"), filepath.Join(dir, "b", "brief.md")
	for name, c := range map[string]struct {
		be   Backend
		edit func(*Container)
		err  string
		ran  []string // the docker calls made
	}{
		"no run volume": {be: &Claude{}, edit: func(c *Container) { c.RunID = "missing-r1" }, err: "no volume run-missing-r1",
			ran: []string{"volume inspect --format {{.Name}} run-missing-r1"}},
		"no sign-in volume": {be: &Agy{}, edit: func(c *Container) { c.AgyAuth = "missing-auth" }, err: "missing-auth does not exist",
			ran: []string{"volume inspect --format {{.Name}} run-r1", "volume inspect --format {{.Name}} missing-auth"}},
		"no codex sign-in volume": {be: &Codex{}, edit: func(c *Container) { c.CodexAuth = "missing-auth" }, err: "codex sign-in volume missing-auth does not exist: sign in with `factory login codex`",
			ran: []string{"volume inspect --format {{.Name}} run-r1", "volume inspect --format {{.Name}} missing-auth"}},
		"codex sign-in volume unnamed": {be: &Codex{}, edit: func(*Container) {}, err: "needs the sign-in volume",
			ran: []string{"volume inspect --format {{.Name}} run-r1"}},
		"inputs on one file": {be: &Claude{}, edit: func(c *Container) { c.Inputs = []string{a, b} }, err: "would both be brief.md"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			ctr := testContainer()
			c.edit(ctr)
			_, err := c.be.Start(context.Background(), Spec{Model: "m", Prompt: "p", Container: ctr, LogPath: filepath.Join(t.TempDir(), "run.log")})
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Fatalf("Start: %v, want %q", err, c.err)
			}
			got := readLines(t, calls)
			if len(c.ran) == 0 {
				c.ran = []string{""}
			}
			if !slices.Equal(got, c.ran) {
				t.Errorf("docker calls %q, want %q", got, c.ran)
			}
		})
	}
}

// A container that cannot be removed keeps the pid file, for CleanupStale, and
// Kill tries again; the run's log says why.
func TestKillKeepsThePIDFileWhenRemovalFails(t *testing.T) {
	calls, envFile := standInDocker(t)
	dir := t.TempDir()
	ctr := testContainer()
	ctr.RunID = "down-r1"
	pidPath, logPath := filepath.Join(dir, "run.pid"), filepath.Join(dir, "run.log")
	r, err := (&Claude{}).Start(context.Background(), Spec{Model: "m", Prompt: "p", Container: ctr, LogPath: logPath, PIDPath: pidPath})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(envFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent never started")
		}
	}
	r.Kill()
	r.Wait()
	rms := 0
	for _, c := range readLines(t, calls) {
		if strings.HasPrefix(c, "rm --force factory-down-r1-agent-") {
			rms++
		}
	}
	if rms != 2 {
		t.Errorf("docker rm called %d times, want 2: at the exit and in Kill", rms)
	}
	if _, err := os.Stat(pidPath); err != nil {
		t.Errorf("the pid file is gone with the container still there: %v", err)
	}
	b, _ := os.ReadFile(logPath)
	if !strings.Contains(string(b), "factory: removing container factory-down-r1-agent-") {
		t.Errorf("the log does not say the removal failed:\n%s", b)
	}
}

// CleanupStale removes a run's container whether or not its docker CLI is
// still there, keeps the pid file until it has, and reads pid files of the
// older formats.
func TestCleanupStaleRemovesTheContainer(t *testing.T) {
	calls, _ := standInDocker(t)
	gone := func(t *testing.T) int { // the pid of a process that has exited
		cmd := exec.Command("true")
		if err := cmd.Run(); err != nil {
			t.Skip("no true binary")
		}
		return cmd.Process.Pid
	}
	for name, c := range map[string]struct {
		live     bool   // the docker CLI is still running
		ctr      string // the pid file's container line
		bin      string
		want     bool
		wantRm   bool
		keepFile bool
	}{
		"live CLI":                {live: true, ctr: "factory-r2-agent-0123abcd", bin: "docker", want: true, wantRm: true},
		"CLI gone, container on":  {ctr: "factory-r3-agent-0123abcd", bin: "docker", want: true, wantRm: true},
		"CLI and container gone":  {ctr: "factory-gone-agent-0123abcd", bin: "docker", wantRm: true},
		"docker says no such":     {ctr: "factory-nosuch-agent-0123abcd", bin: "docker", wantRm: true},
		"docker down":             {ctr: "factory-down-agent-0123abcd", bin: "docker", wantRm: true, keepFile: true},
		"live CLI, docker down":   {live: true, ctr: "factory-down-agent-0123abcd", bin: "docker", want: true, wantRm: true, keepFile: true},
		"host run":                {bin: "claude", keepFile: true},
		"compose container":       {ctr: "factory-web-1", bin: "docker", keepFile: true},
		"container option as one": {ctr: "--all", bin: "docker", keepFile: true},
		"bare run name":           {ctr: "factory-r1", bin: "docker", keepFile: true},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			pid := 0
			var done chan struct{}
			if c.live {
				cmd := exec.Command("docker", "run", "--rm", "--init", "--name", "factory-r1")
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				done = make(chan struct{})
				go func() { _ = cmd.Wait(); close(done) }()
				t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-done })
				pid = cmd.Process.Pid
				time.Sleep(100 * time.Millisecond) // the stand-in is running its sleep
			} else {
				pid = gone(t)
			}
			pidPath := filepath.Join(t.TempDir(), "run.pid")
			if err := writePID(pidPath, pid, c.bin, c.ctr); err != nil {
				t.Fatal(err)
			}
			got, cleanupErr := CleanupStale(t.Context(), pidPath)
			if got != c.want {
				t.Errorf("cleanup = %v, %v; want found %v", got, cleanupErr, c.want)
			}
			if c.live {
				select {
				case <-done:
				case <-time.After(15 * time.Second):
					t.Error("the docker CLI is still running")
				}
			}
			rm := slices.Contains(readLines(t, calls), "rm --force "+c.ctr)
			if rm != c.wantRm {
				t.Errorf("docker rm called: %v, want %v", rm, c.wantRm)
			}
			if _, err := os.Stat(pidPath); (err == nil) != c.keepFile {
				t.Errorf("pid file kept: %v, want %v (cleanup error: %v)", err == nil, c.keepFile, cleanupErr)
			}
		})
	}
	// A pid file of the oldest format, a pid alone, names no container.
	pidPath := filepath.Join(t.TempDir(), "run.pid")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(gone(t))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err := CleanupStale(t.Context(), pidPath); found || err != nil {
		t.Errorf("cleanup of exited process = %v, %v, want false, nil", found, err)
	}
}

// fakeImage is a tiny image set up as the factory's are (user agent, /work,
// ~/.gemini and ~/.codex owned by it, jq) whose claude, agy and codex are
// scripts that print a run reporting what they saw: their input file,
// environment, working folder and sign-in. A prompt of "sleep" makes claude
// hang, deaf to SIGTERM, so only removing its container stops it; one that
// ends in "refresh" makes codex rotate its sign-in, as Codex does when it
// is stale.
const fakeImage = "factory-itest-agent"

const fakeDockerfile = `FROM alpine:3.22
RUN apk add --no-cache jq \
 && adduser -D -u 1000 agent \
 && mkdir -p /work /home/agent/.gemini /home/agent/.codex \
 && chown agent:agent /work /home/agent/.gemini /home/agent/.codex
COPY claude agy codex /usr/local/bin/
USER agent
`

const imageClaude = `#!/bin/sh
sid=; prev=; last=
for a in "$@"; do
  case "$prev" in --session-id|--resume) sid=$a ;; esac
  prev=$a; last=$a
done
if [ "$last" = sleep ]; then trap '' TERM; exec sleep 300; fi
printf '{"type":"system","subtype":"init","session_id":"%s","model":"fake"}\n' "$sid"
printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"%s|%s|%s|%s|%s"}\n' \
  "$sid" "$(cat /work/.factory/brief.md)" "$CLAUDE_CONFIG_DIR" "$CLAUDE_CODE_OAUTH_TOKEN" "$(pwd)" "${GH_TOKEN:-none}"
`

const imageAgy = `#!/bin/sh
if [ "$1" = usage ]; then
  [ "$(cat /home/agent/.gemini/token)" = signed-in ] || exit 1
  printf '{"command":{"data":{"groups":[{"name":"Fake","description":"Models: M","buckets":[{"name":"weekly","remaining_fraction":0}]}]}}}\n'
  exit 0
fi
for a in "$@"; do last=$a; done
case "$last" in *fail) printf '{"event":"result","result":{"status":"ERROR","error":"quota"}}\n'; exit 1 ;; esac
printf '{"event":"init","conversation_id":"c1","init":{"model":"fake"}}\n'
p=${last#-p=}
printf '{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"%s|%s|%s|%s"}}\n' \
  "$(cat /home/agent/.gemini/token)" "$AGY_CLI_DISABLE_AUTO_UPDATE" "$(printf '%s\n' "$p" | head -n 1 | cut -c1-32)" "$(printf '%s\n' "$p" | tail -n 1)"
`

const imageCodex = `#!/bin/sh
schema=/dev/null; thread=t1; prev=
for a in "$@"; do
  case "$prev" in --output-schema) schema=$a ;; resume) thread=$a ;; esac
  prev=$a; last=$a
done
auth=$CODEX_HOME/auth.json
token=$(jq -r .tokens.refresh_token "$auth")
case "$last" in *refresh)
  jq -c '.tokens.refresh_token = "rotated" | .last_refresh = (now | todateiso8601)' "$auth" > "$auth.new" && mv "$auth.new" "$auth" ;;
esac
echo thread > "$CODEX_HOME/$thread"
printf '{"type":"thread.started","thread_id":"%s"}\n{"type":"turn.started"}\n' "$thread"
printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s|%s|%s|%s|%s"}}\n' \
  "$token" "$(tr -d '"' < "$schema")" "$(pwd)" "$(printf '%s\n' "$last" | head -n 1 | cut -c1-32)" "$(ls "$CODEX_HOME" | tr '\n' ' ')"
printf '{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}\n'
`

// needDocker skips the test under -short, or when there is no docker daemon
// to talk to.
func needDocker(t *testing.T) container.Docker { //nolint:unparam // the caller takes its client from the check that skips without one
	t.Helper()
	if testing.Short() {
		t.Skip("docker test skipped under -short")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker info fails: no daemon")
	}
	return container.Docker{}
}

// TestContainerRun runs the claude and agy adapters' agent step in a
// container, with stand-ins for the agents, and kills one.
func TestContainerRun(t *testing.T) {
	d := needDocker(t)
	ctx := context.Background()
	build := t.TempDir()
	for name, body := range map[string]string{"Dockerfile": fakeDockerfile, "claude": imageClaude, "agy": imageAgy, "codex": imageCodex} {
		if err := os.WriteFile(filepath.Join(build, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Build(ctx, fakeImage, filepath.Join(build, "Dockerfile"), build, nil, ""); err != nil {
		t.Fatal(err)
	}
	// The network is the factory's; a test that made it removes it.
	out, err := d.Output(ctx, "network", "ls", "--quiet", "--filter", "name=^"+container.Network+"$")
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		t.Cleanup(func() {
			if _, err := d.Output(context.Background(), "network", "rm", container.Network); err != nil {
				t.Error(err)
			}
		})
	}
	if err := d.NetworkEnsure(ctx, container.Network); err != nil {
		t.Fatal(err)
	}
	// The mirror is bind-mounted, so it must be a folder the docker daemon
	// sees: Colima's VM shares the home folder, not the temp folder.
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Skip("no cache folder")
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	mirror, err := os.MkdirTemp(cache, "factory-itest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(mirror) })
	if err := os.WriteFile(filepath.Join(mirror, "probe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if d.Run(ctx, "run", "--rm", "--network", "none", "--mount", "type=bind,src="+mirror+",dst=/m,readonly",
		"--entrypoint", "test", fakeImage, "-f", "/m/probe") != nil {
		t.Skip("the docker daemon cannot mount a folder of the cache folder")
	}

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	auth := "factory-itest-auth-" + suffix
	t.Cleanup(func() {
		if err := d.VolumeRemove(context.Background(), auth); err != nil {
			t.Error(err)
		}
	})
	if err := d.Run(ctx, "run", "--rm", "--network", "none", "--user", "0", "--mount", "type=volume,src="+auth+",dst=/a",
		"--entrypoint", "sh", fakeImage, "-c", "echo signed-in > /a/token && chmod 600 /a/token && chown -R 1001:1001 /a"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte("the brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeAuth := "factory-itest-claude-auth-" + suffix
	t.Cleanup(func() {
		if err := d.VolumeRemove(context.Background(), claudeAuth); err != nil {
			t.Error(err)
		}
	})
	store, err := container.ClaudeTokenStoreArgs(fakeImage, claudeAuth)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RunInput(ctx, strings.NewReader("tok\n"), store...); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN", "secret")

	// agents lists the run's agent containers, by their label.
	agents := func(t *testing.T, id string) []string {
		t.Helper()
		out, err := d.Output(ctx, "ps", "--all", "--quiet", "--filter", "label="+container.RunLabel+"="+id)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}
	// newRun makes a run's volume with its clone's folder, as the clone step
	// leaves it.
	newRun := func(t *testing.T, name string) *Container {
		t.Helper()
		id := "itest-" + name + "-" + suffix
		t.Cleanup(func() {
			for _, c := range append(agents(t, id), container.Name(id)+"-input", container.Name(id)+"-seed", container.Name(id)+"-save") {
				if err := d.Remove(context.Background(), c); err != nil {
					t.Error(err)
				}
			}
			if err := d.VolumeRemove(context.Background(), container.Volume(id)); err != nil {
				t.Error(err)
			}
		})
		if err := d.Run(ctx, "run", "--rm", "--network", "none", "--mount", "type=volume,src="+container.Volume(id)+",dst=/work",
			"--entrypoint", "mkdir", fakeImage, container.RepoDir); err != nil {
			t.Fatal(err)
		}
		return &Container{Image: fakeImage, RunID: id, Mirror: mirror, Limits: container.Limits{CPUs: 1, Memory: "256m", PIDs: 128},
			ClaudeAuth: claudeAuth, AgyAuth: auth, Inputs: []string{brief}}
	}

	t.Run("claude", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "run.log")
		s := Spec{Model: "m", Prompt: "/work/.factory/brief.md", SessionID: "s1", Container: newRun(t, "claude"), LogPath: logPath}
		c := &Claude{}
		r, err := c.Start(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		res := r.Wait()
		b, _ := os.ReadFile(logPath)
		if res.ExitCode != 0 || res.SessionID != "s1" || res.Text != "the brief|/work/.claude-config|tok|/work/repo|none" {
			t.Errorf("result %+v\nlog:\n%s", res, b)
		}
		if p := c.Parse(logPath, time.Now()); p.Text != res.Text || p.SessionID != "s1" {
			t.Errorf("Parse = %+v", p)
		}
	})

	t.Run("agy", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "run.log")
		r, err := (&Agy{}).Start(ctx, Spec{Model: "m", Prompt: "go", Container: newRun(t, "agy"), LogPath: logPath})
		if err != nil {
			t.Fatal(err)
		}
		res := r.Wait()
		b, _ := os.ReadFile(logPath)
		if res.ExitCode != 0 || res.SessionID != "c1" || res.Text != "signed-in|1|You run in a throwaway container|go" {
			t.Errorf("result %+v\nlog:\n%s", res, b)
		}
	})

	// A failed run's quota is looked up in a container signed in as the
	// run was: the host has no agy sign-in.
	t.Run("agy limit", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "run.log")
		r, err := (&Agy{}).Start(ctx, Spec{Model: "m", Prompt: "fail", Container: newRun(t, "limit"), LogPath: logPath})
		if err != nil {
			t.Fatal(err)
		}
		res := r.Wait()
		var limit *agentrun.LimitError
		if !errors.As(res.Err, &limit) {
			t.Errorf("result %+v: no usage limit", res)
		}
	})

	// The probe between runs asks in a volume of its own, with no clone.
	t.Run("agy probe", func(t *testing.T) {
		ctr := newRun(t, "probe")
		if err := d.VolumeRemove(ctx, container.Volume(ctr.RunID)); err != nil {
			t.Fatal(err)
		}
		if err := d.VolumeCreate(ctx, container.Volume(ctr.RunID), ""); err != nil {
			t.Fatal(err)
		}
		ctr.Inputs = nil
		err := (&Agy{}).Probe(ctx, Spec{Model: "m", Container: ctr})
		if _, ok := errors.AsType[*agentrun.LimitError](err); !ok {
			t.Errorf("Probe = %v, want a usage limit", err)
		}
	})

	// A codex run is signed in from the sign-in volume; the sign-in it
	// refreshed is in the volume when it has exited, for the next run, and
	// a resumed run finds its thread.
	t.Run("codex", func(t *testing.T) {
		codexAuth := "factory-itest-codex-" + suffix
		t.Cleanup(func() {
			if err := d.VolumeRemove(context.Background(), codexAuth); err != nil {
				t.Error(err)
			}
		})
		// inAuth runs script as root with the sign-in volume at /a.
		inAuth := func(t *testing.T, script string) string {
			t.Helper()
			out, err := d.Output(ctx, "run", "--rm", "--network", "none", "--user", "0", "--mount", "type=volume,src="+codexAuth+",dst=/a",
				"--entrypoint", "sh", fakeImage, "-c", script)
			if err != nil {
				t.Fatal(err)
			}
			return string(out)
		}
		inAuth(t, "true")
		ctr := newRun(t, "codex")
		ctr.ClaudeAuth, ctr.AgyAuth, ctr.CodexAuth = "", "", codexAuth
		run := func(t *testing.T, s Spec) agentrun.Result {
			t.Helper()
			s.Model, s.Container, s.JSONSchema, s.LogPath = "m", ctr, `{"type":"object"}`, filepath.Join(t.TempDir(), "run.log")
			r, err := (&Codex{}).Start(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			res := r.Wait()
			if b, _ := os.ReadFile(s.LogPath); res.ExitCode != 0 || res.IsError {
				t.Fatalf("result %+v\nlog:\n%s", res, b)
			}
			return res
		}

		_, err := (&Codex{}).Start(ctx, Spec{Model: "m", Prompt: "go", Container: ctr, LogPath: filepath.Join(t.TempDir(), "run.log")})
		if err == nil || !strings.Contains(err.Error(), "has no auth.json") || !strings.Contains(err.Error(), "factory login codex") {
			t.Fatalf("Start with an empty sign-in volume: %v", err)
		}
		// A sign-in as one made in another image leaves it: of another
		// user, readable by it alone.
		inAuth(t, `echo '{"auth_mode":"chatgpt","tokens":{"refresh_token":"signed-in"},"last_refresh":"2026-01-01T00:00:00Z"}' > /a/auth.json && chmod 600 /a/auth.json && chown -R 1001:1001 /a`)
		const saw = "|{type:object}|/work/repo|You run in a throwaway container|"

		res := run(t, Spec{Prompt: "go"})
		if res.SessionID != "t1" || res.Text != "signed-in"+saw+"auth.json t1 " {
			t.Errorf("the first run: %+v", res)
		}
		const volume = `jq -r .tokens.refresh_token /a/auth.json; stat -c '%u %a' /a/auth.json; ls -A /a | wc -l`
		if got := inAuth(t, volume); got != "signed-in\n1001 600\n1\n" {
			t.Errorf("after a run that refreshed nothing, the volume holds %q", got)
		}

		if res := run(t, Spec{Prompt: "go refresh", Resume: true, SessionID: "t1"}); res.SessionID != "t1" || res.Text != "signed-in"+saw+"auth.json t1 " {
			t.Errorf("the resumed run: %+v", res)
		}
		if got := inAuth(t, volume); got != "rotated\n1001 600\n1\n" {
			t.Errorf("after a run that refreshed, the volume holds %q", got)
		}

		if res := run(t, Spec{Prompt: "go", Resume: true, SessionID: "t1"}); res.Text != "rotated"+saw+"auth.json t1 " {
			t.Errorf("the run after the refresh: %+v", res)
		}
	})

	t.Run("kill", func(t *testing.T) {
		ctr := newRun(t, "kill")
		r, err := (&Claude{}).Start(ctx, Spec{Model: "m", Prompt: "sleep", Container: ctr, LogPath: filepath.Join(t.TempDir(), "run.log")})
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(30 * time.Second); len(agents(t, ctr.RunID)) == 0; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the agent's container never ran")
			}
		}
		r.Kill()
		if !r.Wait().Killed {
			t.Error("the run is not marked killed")
		}
		if left := agents(t, ctr.RunID); len(left) > 0 {
			t.Errorf("the agent's container %v outlived Kill", left)
		}
	})
}

func TestCleanupStaleTriesContainerWhenProcessCheckFails(t *testing.T) {
	calls, _ := standInDocker(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := filepath.Join(dir, "run.pid")
	const ctr = "factory-recovery-agent-0123abcd"
	if err := writePID(path, 1, "audit-helper", ctr); err != nil {
		t.Fatal(err)
	}
	found, err := CleanupStale(t.Context(), path)
	if !found || err == nil {
		t.Fatalf("cleanup returned found=%v, error=%v; want container removed with a process check error", found, err)
	}
	if !slices.Contains(readLines(t, calls), "rm --force "+ctr) {
		t.Fatal("container removal was skipped after the process check failed")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("cleanup lost the ownership record: %v", err)
	}
}
