package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/events"
)

func TestPlanPromptAlwaysStartsTheSkill(t *testing.T) {
	if got := planPrompt(""); got != "" {
		t.Errorf("no goal: %q", got)
	}
	if got := planPrompt("clean the tests"); got != "plan clean the tests" {
		t.Errorf("goal: %q", got)
	}
}

func TestInteractiveBackends(t *testing.T) {
	for name, backend := range agent.Backends() {
		if _, ok := backend.(interactiveBackend); ok != (name == "claude") {
			t.Errorf("%s interactive support = %v", name, ok)
		}
	}
}

// standInDocker is a docker CLI that logs each command line to dir/log and
// plays a session: its container runs until it is removed by name, or ends
// once its door runs on the host when dir/exit exists, and exists only a second after docker run
// started when dir/late does, so that a removal before then finds none;
// with dir/fail docker run fails as docker itself does, and with
// dir/killed it is killed by a signal; a transcript step
// prints dir/transcript; with dir/down the daemon does not answer. While
// the container runs, a docker exec into it stays until it is removed, and
// the one that listens for the session's connections names one, as a
// session that started its factory tools does, so the host starts a door.
const standInDocker = `#!/bin/sh
d=%s
printf '%%s\n' "$*" >> "$d/log"
[ -f "$d/down" ] && { echo "cannot connect to the docker daemon" >&2; exit 1; }
case "$*" in
  "run --rm --init "*)
    [ -f "$d/fail" ] && { echo "docker: Error response from daemon" >&2; exit 125; }
    [ -f "$d/killed" ] && kill -KILL $$
    touch "$d/starting"
    [ -f "$d/late" ] && sleep 1
    rm -f "$d/removed"; touch "$d/running"
    if [ -f "$d/exit" ]; then
      i=0; while [ ! -s "$d/door.pids" ] && [ "$i" -lt 400 ]; do sleep 0.05; i=$((i+1)); done
      exit 0
    fi
    while [ ! -f "$d/removed" ]; do sleep 0.05; done; exit 137 ;;
  "rm --force "*-agent-*) touch "$d/removed" ;;
  "exec "*)
    [ -f "$d/running" ] && [ ! -f "$d/removed" ] || exit 1
    case "$*" in *connect*) echo 1 ;; esac
    while [ ! -f "$d/removed" ]; do sleep 0.05; done; exit 1 ;;
  "run "*-clone\ *) echo made ;;
  "run "*-save\ *) echo kept ;;
  "run "*-transcript\ *" subagents") ;;
  "run "*-transcript\ *) cat "$d/transcript" ;;
  "build "*) printf 'sha256:%%064d\n' 1 ;;
  "network ls"*) echo abc ;;
  "network inspect"*enable_icc*) echo false ;;
esac
exit 0
`

// planFixture is a registered repo behind its origin, a stand-in docker on
// PATH whose folder it returns, and a door command that records its pid.
func planFixture(t *testing.T) (r *dispatch.Repo, c config.Containers, dir, door string) {
	t.Helper()
	for _, bin := range []string{"git", "sh"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not on PATH")
		}
	}
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	git := func(dir string, args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	tmp := t.TempDir()
	origin, lead := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "app")
	git(tmp, "init", "-q", "--bare", "-b", "main", origin)
	git(tmp, "clone", "-q", origin, lead)
	git(lead, "checkout", "-q", "-b", "main")
	// Match the journal exclusions installed by factory init.
	if err := os.WriteFile(filepath.Join(lead, ".gitignore"), []byte(".factory/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(lead, "add", ".gitignore")
	git(lead, "commit", "-q", "-m", "first")
	git(lead, "push", "-q", "origin", "main")

	dir = filepath.Join(tmp, "docker")
	plugin := filepath.Join(tmp, "plugin")
	for _, d := range []string{dir, plugin} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	door = filepath.Join(dir, "door")
	for path, script := range map[string]string{
		filepath.Join(dir, "docker"): fmt.Sprintf(standInDocker, dir),
		door:                         "#!/bin/sh\necho $$ >> " + dir + "/door.pids\nexec cat >/dev/null\n",
	} {
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const msg = `{"type":"assistant","message":{"id":"a","model":"claude-opus-5-6","usage":{"input_tokens":42}}}`
	if err := os.WriteFile(filepath.Join(dir, "transcript"), []byte(msg+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix:///stand-in.sock")

	cfg := &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:m@high"}, Implement: config.ModelList{"codex:c"}}}
	r = dispatch.NewRepo(lead, cfg)
	r.SetFacts(dispatch.Facts{Branch: "main"})
	r.Mirror, r.PluginDir = filepath.Join(tmp, "mirror"), plugin
	c = config.Containers{CPUs: 1, Memory: "1g", PIDs: 64, ClaudeAuthVolume: "claude-vol", AgyAuthVolume: "agy-vol", CodexAuthVolume: "codex-vol"}
	return r, c, dir, door
}

func ready(context.Context) error { return nil }

// dockerLog is what the stand-in docker ran, a command line each.
func dockerLog(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// checkNothingLeft: the session's container was removed by name and its
// volume after it, nothing docker was asked to make carries the label a
// dispatcher's sweep selects on, and no door process is left: with door,
// one was started for the session's connection, and has exited.
func checkNothingLeft(t *testing.T, dir string, door bool) {
	t.Helper()
	log := dockerLog(t, dir)
	removed, volume := -1, -1
	for i, line := range log {
		if strings.Contains(line, container.HomeLabel) {
			t.Errorf("a dispatcher's sweep would remove what this made: %s", line)
		}
		if strings.HasPrefix(line, "rm --force factory-") && strings.Contains(line, ".plan-agent-") {
			removed = i
		}
		if strings.HasPrefix(line, "volume rm --force run-") && strings.HasSuffix(line, ".plan") {
			volume = i
		}
	}
	if removed < 0 || volume < removed {
		t.Errorf("container removed at line %d, volume at %d; want the container by name, then the volume:\n%s", removed, volume, strings.Join(log, "\n"))
	}
	pids, _ := os.ReadFile(filepath.Join(dir, "door.pids"))
	if door && len(strings.Fields(string(pids))) == 0 {
		t.Error("no door process was started on the host, so its cleanup is not shown")
	}
	for _, field := range strings.Fields(string(pids)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatalf("door pid %q: %v", field, err)
		}
		if err := syscall.Kill(pid, 0); err == nil {
			t.Errorf("door process %d is still running", pid)
		}
	}
}

// factory plan runs the planner in a container on the runs' network, in a
// fresh clone of the default branch from the mirror as just fetched, signed
// in to every provider the config uses, with its door on the host; when the
// session ends, its container and volume are removed, its transcript is on
// the host and its usage is in the journal.
func TestPlanSessionRunsInAContainer(t *testing.T) {
	r, c, dir, door := planFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "exit"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	override := "claude:outside@max"
	cmd := planCmd{Model: &override, Goal: []string{"a", "goal"}}
	if err := cmd.planSession(context.Background(), r, c, agent.Backends(), nil, door, ready); err != nil {
		t.Fatal(err)
	}
	checkNothingLeft(t, dir, true)
	log := dockerLog(t, dir)
	all := strings.Join(log, "\n")
	var session string
	for _, line := range log {
		if strings.HasPrefix(line, "run --rm --init ") {
			session = line
		}
	}
	for _, want := range []string{"--network " + container.Network, "--mount type=bind,src=" + r.Mirror + ",dst=/mirror,readonly",
		"--permission-mode bypassPermissions", "--model outside", "--effort max", "--plugin-dir " + container.PluginDir,
		"--strict-mcp-config", "-- /factory:plan-beads plan a goal", "src=claude-vol", container.CodexHomeTarget} {
		if !strings.Contains(session, want) {
			t.Errorf("no %q in the session's command line:\n%s", want, session)
		}
	}
	for _, bad := range []string{"--restricted", "--allowedTools", "--tools", "--settings", door, r.Path, "docker.sock", "agy-vol"} {
		if strings.Contains(session, bad) {
			t.Errorf("%q in the session's command line:\n%s", bad, session)
		}
	}
	// What a killed session left is removed by its run label; then the
	// clone, the Codex seed and save, and the first-run settings.
	for _, want := range []string{"ps --all --filter label=" + container.RunLabel + "=", "-clone ", "-seed ", "src=codex-vol,dst=/auth,readonly", "-save ", "-session-seed ",
		"hasCompletedOnboarding", "hasTrustDialogAccepted", "skipDangerousModePermissionPrompt"} {
		if !strings.Contains(all, want) {
			t.Errorf("docker never ran %q:\n%s", want, all)
		}
	}
	events0, err := r.Log.Read()
	if err != nil || len(events0) != 2 || events0[0].Event != events.PlanStarted || events0[1].Event != events.PlanEnded ||
		events0[0].Run != events0[1].Run || events0[1].Usage == nil || events0[1].Usage.Input != 42 || events0[1].Pricing == nil {
		t.Fatalf("planning journal = %+v, %v", events0, err)
	}
	main, _ := dispatch.TranscriptPaths(r, events0[1].Run)
	if b, err := os.ReadFile(main); err != nil || !strings.Contains(string(b), `"input_tokens":42`) {
		t.Errorf("transcript on the host: %q, %v", b, err)
	}
}

// Ctrl-C does not end the session; a SIGTERM sent to factory plan does, and
// so does the SIGHUP of a closed terminal, even before docker has made the
// container: each leaves no container, volume or door process, and the
// session's end is still recorded. A second session of the repo is refused
// while the first runs.
func TestPlanSessionStopsOnASignal(t *testing.T) {
	for name, tc := range map[string]struct {
		sig  syscall.Signal
		late bool
	}{
		"SIGTERM":                             {sig: syscall.SIGTERM},
		"SIGHUP":                              {sig: syscall.SIGHUP},
		"SIGTERM before the container exists": {sig: syscall.SIGTERM, late: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, c, dir, door := planFixture(t)
			wait := "running"
			if tc.late {
				wait = "starting"
				if err := os.WriteFile(filepath.Join(dir, "late"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var second error
			var early bool
			signalled := make(chan struct{})
			go func() {
				defer close(signalled)
				for range 400 {
					if _, err := os.Stat(filepath.Join(dir, wait)); err == nil {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				if !tc.late {
					// The session's factory tools are connected: a door runs on the host.
					for range 400 {
						if b, _ := os.ReadFile(filepath.Join(dir, "door.pids")); len(b) > 0 {
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					second = (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), nil, door, ready)
					_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
					time.Sleep(300 * time.Millisecond)
					_, err := os.Stat(filepath.Join(dir, "removed"))
					early = err == nil
				}
				_ = syscall.Kill(os.Getpid(), tc.sig)
			}()
			start := time.Now()
			err := (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), nil, door, ready)
			<-signalled
			if err == nil || !strings.Contains(err.Error(), "stopped by a signal") {
				t.Fatalf("planSession = %v, want stopped by a signal", err)
			}
			if took := time.Since(start); took > stopDeadline/2 {
				t.Errorf("the session took %s to stop", took)
			}
			if early {
				t.Error("Ctrl-C removed the session's container")
			}
			if !tc.late && !errors.Is(second, dispatch.ErrPlanRunning) {
				t.Errorf("second session = %v, want %v", second, dispatch.ErrPlanRunning)
			}
			checkNothingLeft(t, dir, !tc.late)
			if log, err := r.Log.Read(); err != nil || len(log) != 2 || log[1].Event != events.PlanEnded || log[1].Detail != "stopped" {
				t.Errorf("planning journal = %+v, %v; want the session's end recorded as stopped", log, err)
			}
		})
	}
}

// A signal that arrived while the container was being readied starts no
// session, and what was made is removed.
func TestRunOwnerDoesNotStartOnceStopped(t *testing.T) {
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := exec.Command(filepath.Join(t.TempDir(), "never-run"))
	if terminated, err := runOwner(stopped, cmd, "factory-app.plan-agent-00000000", nil); !terminated || err != nil || cmd.Process != nil {
		t.Errorf("runOwner = %v, %v, started %v; want it stopped before it starts", terminated, err, cmd.Process != nil)
	}
}

// When docker cannot start the container, or the docker CLI is killed by a
// signal (as a SIGHUP sent to the whole process group does, at times before
// factory sees its own), factory plan fails: neither is the session's exit.
func TestPlanFailsWhenDockerCannotRun(t *testing.T) {
	for _, mode := range []string{"fail", "killed"} {
		t.Run(mode, func(t *testing.T) {
			r, c, dir, door := planFixture(t)
			if err := os.WriteFile(filepath.Join(dir, mode), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			err := (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), nil, door, ready)
			if err == nil || !strings.Contains(err.Error(), "did not run to its end") {
				t.Fatalf("planSession = %v, want an error saying the session did not run to its end", err)
			}
			checkNothingLeft(t, dir, false)
		})
	}
	for code, want := range map[int]bool{0: false, 1: false, 124: false, 125: true, 126: true, 127: true, 137: false} {
		if dockerFailed(code) != want {
			t.Errorf("dockerFailed(%d) = %v", code, !want)
		}
	}
}

// With docker not working, factory plan stops before any session and
// points to factory doctor.
func TestPlanNeedsDocker(t *testing.T) {
	r, c, dir, door := planFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "down"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), nil, door, dockerReady)
	if err == nil || !strings.Contains(err.Error(), "factory doctor") {
		t.Fatalf("planSession = %v, want a pointer to factory doctor", err)
	}
	for _, line := range dockerLog(t, dir) {
		if strings.HasPrefix(line, "run ") || strings.HasPrefix(line, "volume create") {
			t.Errorf("docker was asked to %s", line)
		}
	}
}

func TestPlanRefusesLimitedModelBeforeClone(t *testing.T) {
	cfg := &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:a", "claude:b"}}}
	r := dispatch.NewRepo(t.TempDir(), cfg)
	paused := map[string]config.Limit{"claude:weekly": {Model: "claude:a", Until: time.Now().Add(time.Hour)}}
	err := (planCmd{}).planSession(t.Context(), r, config.Containers{}, agent.Backends(), paused, "", func(context.Context) error {
		t.Fatal("started a session")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "factory plan --model claude:b") {
		t.Fatalf("want alternative before cloning, got %v", err)
	}
}
