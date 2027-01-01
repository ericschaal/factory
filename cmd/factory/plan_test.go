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
		if _, ok := backend.(agent.Interactive); ok != (name != "agy") {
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
// prints dir/transcript, and dir/recipe is a script the container runs; with dir/down the daemon does not answer. While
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
    [ -f "$d/recipe" ] && . "$d/recipe"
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
	skill := filepath.Join(plugin, "skills", "plan-beads")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Plan with the lead.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c = config.Containers{CPUs: 1, Memory: "1g", PIDs: 64, ClaudeAuthVolume: "claude-vol", AgyAuthVolume: "agy-vol", CodexAuthVolume: "codex-vol"}
	return r, c, dir, door
}

func ready(context.Context) error { return nil }

// noControl is a control state with no limits, of the test's own.
func noControl(t *testing.T) config.ControlFile {
	return config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
}

// dockerLog is what the stand-in docker ran, a command line each.
func dockerLog(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// checkNothingLeft: the session's container was removed by name, then the
// Codex sign-in it may have refreshed was saved, and then its volume was
// removed; nothing docker was asked to make carries the label a
// dispatcher's sweep selects on, and no door process is left: with door,
// one was started for the session's connection, and has exited.
func checkNothingLeft(t *testing.T, dir string, door bool) {
	t.Helper()
	log := dockerLog(t, dir)
	removed, saved, volume := -1, -1, -1
	for i, line := range log {
		if strings.Contains(line, container.HomeLabel) {
			t.Errorf("a dispatcher's sweep would remove what this made: %s", line)
		}
		if strings.HasPrefix(line, "rm --force factory-") && strings.Contains(line, ".plan-agent-") {
			removed = i
		}
		if strings.Contains(line, "-save ") && strings.Contains(line, "src=codex-vol,dst=/auth ") {
			saved = i
		}
		if strings.HasPrefix(line, "volume rm --force run-") && strings.HasSuffix(line, ".plan") {
			volume = i
		}
	}
	if removed < 0 || saved < removed || volume < saved {
		t.Errorf("container removed at line %d, sign-in saved at %d, volume removed at %d; want them in that order:\n%s", removed, saved, volume, strings.Join(log, "\n"))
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
	if err := cmd.planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, ready); err != nil {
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

// factory plan on a Codex model runs Codex in the same container, with its
// home readied, its door on the host, and its usage and transcript kept.
func TestPlanSessionOnCodex(t *testing.T) {
	r, c, dir, door := planFixture(t)
	const thread = `{"type":"session_meta","payload":{"id":"t"}}
{"type":"turn_context","payload":{"model":"gpt"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":42},"last_token_usage":{"input_tokens":42}}}}
`
	for name, text := range map[string]string{"exit": "", "transcript": thread} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := planCmd{Model: new("codex:gpt@high"), Goal: []string{"a", "goal"}}
	if err := cmd.planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, ready); err != nil {
		t.Fatal(err)
	}
	checkNothingLeft(t, dir, true)
	all := strings.Join(dockerLog(t, dir), "\n")
	_, session, ok := strings.Cut(all, "run --rm --init ")
	if !ok {
		t.Fatalf("no session:\n%s", all)
	}
	for _, want := range []string{"codex -m gpt --dangerously-bypass-approvals-and-sandbox", `model_reasoning_effort="high"`, "mcp_servers.factory_",
		"Base directory for this skill: " + container.PluginDir + "/skills/plan-beads", "Plan with the lead.", "ARGUMENTS: plan a goal"} {
		if !strings.Contains(session, want) {
			t.Errorf("no %q in the session's command line:\n%s", want, session)
		}
	}
	for _, want := range []string{"src=codex-vol,dst=/auth,readonly", "-session-seed ", "-codex-session-seed ", `trust_level = "trusted"`} {
		if !strings.Contains(all, want) {
			t.Errorf("docker never ran %q:\n%s", want, all)
		}
	}
	log, err := r.Log.Read()
	if err != nil || len(log) != 2 || log[1].Event != events.PlanEnded || log[1].Model != "codex:gpt@high" || log[1].Usage == nil || log[1].Usage.Input != 42 {
		t.Fatalf("planning journal = %+v, %v", log, err)
	}
	main, _ := dispatch.TranscriptPaths(r, log[1].Run)
	if b, err := os.ReadFile(main); err != nil || string(b) != thread {
		t.Errorf("transcript on the host: %q, %v", b, err)
	}
}

// A session that ends at its usage limit leaves it in the control state, so
// the next factory plan on that provider refuses until its reset time, and
// one on another provider does not.
func TestPlanRefusesAfterASessionHitItsLimit(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(2 * time.Hour).Truncate(time.Second)
	at := now.Format(time.RFC3339Nano)
	for provider, tc := range map[string]struct{ transcript, model, other string }{
		"claude": {fmt.Sprintf(`{"type":"assistant","timestamp":%q,"isApiErrorMessage":true,"apiErrorType":"rate_limit_error","apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":%d}},"message":{"id":"a","content":[{"type":"text","text":"limit"}]}}`, at, reset.Unix()),
			"claude:m", "codex:m"},
		"codex": {fmt.Sprintf(`{"type":"event_msg","timestamp":%q,"payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":100,"resets_at":%d}}}}
{"type":"event_msg","timestamp":%q,"payload":{"type":"task_complete","error":{"message":"You've hit your usage limit.","codex_error_info":"usage_limit_exceeded"}}}`, at, reset.Unix(), at),
			"codex:m", "claude:m"},
	} {
		t.Run(provider, func(t *testing.T) {
			r, c, dir, door := planFixture(t)
			for name, text := range map[string]string{"exit": "", "transcript": tc.transcript + "\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			control := noControl(t)
			plan := func(model string, ready func(context.Context) error) error {
				return planCmd{Model: &model}.planSession(context.Background(), r, c, agent.Backends(), control, door, true, ready)
			}
			if err := plan(tc.model, ready); err != nil {
				t.Fatal(err)
			}
			state, err := control.Load()
			if err != nil || len(state.Limits) != 1 || !state.Limits[provider].Until.Equal(reset) || state.Limits[provider].Model != tc.model {
				t.Fatalf("limits %+v, %v; want %s until %s", state, err, provider, reset)
			}
			started := errors.New("started")
			start := func(context.Context) error { return started }
			until := state.Limits[provider].Until.Format(time.RFC3339)
			if err := plan(provider+":another", start); err == nil || !strings.Contains(err.Error(), provider+" usage limit until "+until) {
				t.Errorf("the next plan on %s = %v, want a refusal until %s", provider, err, until)
			}
			if err := plan(tc.other, start); !errors.Is(err, started) {
				t.Errorf("a plan on %s = %v, want it to start", tc.other, err)
			}
		})
	}
}

// A limit whose message gives only a time of day is recorded until that
// time, though the recipe's image is in another time zone: the container's
// clock is the factory's to set.
func TestPlanSessionLimitInAnotherTimeZone(t *testing.T) {
	if out, err := exec.Command("date", "-d", "@0", "+%-I:%M %p").Output(); err != nil || len(out) == 0 {
		t.Skip("no GNU date on PATH")
	}
	reset := time.Now().Add(2 * time.Hour).Truncate(time.Minute)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	for provider, line := range map[string]string{
		"claude": fmt.Sprintf(`{"type":"assistant","timestamp":%q,"isApiErrorMessage":true,"apiErrorType":"rate_limit_error","message":{"id":"a","content":[{"type":"text","text":"You've hit your limit · resets RESET"}]}}`, at),
		"codex":  fmt.Sprintf(`{"type":"event_msg","timestamp":%q,"payload":{"type":"task_complete","error":{"message":"You've hit your usage limit. Or try again at RESET.","codex_error_info":"usage_limit_exceeded"}}}`, at),
	} {
		t.Run(provider, func(t *testing.T) {
			r, c, dir, door := planFixture(t)
			recipe := fmt.Sprintf(`zone=JST-9
case " $* " in *" --env TZ "*) zone=$TZ ;; esac
sed "s/RESET/$(TZ=$zone date -d @%d '+%%-I:%%M %%p')/" "$d/message" > "$d/transcript"
`, reset.Unix())
			for name, text := range map[string]string{"exit": "", "message": line + "\n", "recipe": recipe} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			control := noControl(t)
			if err := (planCmd{Model: new(provider + ":m")}).planSession(context.Background(), r, c, agent.Backends(), control, door, true, ready); err != nil {
				t.Fatal(err)
			}
			if state, err := control.Load(); err != nil || !state.Limits[provider].Until.Equal(reset) {
				t.Errorf("limits %+v, %v; want %s until %s", state, err, provider, reset)
			}
		})
	}
}

// Codex runs only on a terminal: without one, factory plan says so before
// it asks docker for anything.
func TestPlanOnCodexNeedsATerminal(t *testing.T) {
	r, c, dir, door := planFixture(t)
	err := (planCmd{Model: new("codex:m")}).planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, false, func(context.Context) error {
		t.Error("started a session")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "run factory plan in a terminal") {
		t.Errorf("planSession = %v, want an error saying to use a terminal", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "log")); err == nil {
		t.Errorf("docker ran:\n%s", b)
	}
}

// A planning session removes a leftover host clone folder from an earlier
// version, leaves other entries in the throwaway clones folder alone, and
// starts cleanly when no leftover folder is there.
func TestPlanSessionRemovesLeftoverHostClone(t *testing.T) {
	r, c, dir, door := planFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "exit"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(r.Git.WorktreesDir(), "plan")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "stale"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(r.Git.WorktreesDir(), "other", "keep")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, ready); err != nil {
		t.Fatalf("first session: %v", err)
	}
	if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("leftover plan folder after session: err = %v, want not exist", err)
	}
	if b, err := os.ReadFile(other); err != nil || string(b) != "keep" {
		t.Errorf("other entry after session: %q, %v; want keep", b, err)
	}

	if err := (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, ready); err != nil {
		t.Fatalf("session without leftover plan folder: %v", err)
	}
}

// Ctrl-C does not end the session; a SIGTERM sent to factory plan does, and
// so does the SIGHUP of a closed terminal, even before docker has made the
// container: each leaves no container, volume or door process, and the
// session's end is still recorded. A second session of the repo is refused
// while the first runs, and leaves any leftover plan folder in place.
func TestPlanSessionStopsOnASignal(t *testing.T) {
	for name, tc := range map[string]struct {
		sig  syscall.Signal
		late bool
		plan planCmd
	}{
		"SIGTERM to a Codex session":          {sig: syscall.SIGTERM, plan: planCmd{Model: new("codex:m")}},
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
			var second, staleErr error
			var early, staleKept bool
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
					stale := filepath.Join(r.Git.WorktreesDir(), "plan", "keep")
					if staleErr = os.MkdirAll(filepath.Dir(stale), 0o755); staleErr == nil {
						staleErr = os.WriteFile(stale, []byte("x"), 0o644)
					}
					second = (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, ready)
					_, err := os.Stat(stale)
					staleKept = err == nil
					_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
					time.Sleep(300 * time.Millisecond)
					_, err = os.Stat(filepath.Join(dir, "removed"))
					early = err == nil
				}
				_ = syscall.Kill(os.Getpid(), tc.sig)
			}()
			start := time.Now()
			err := tc.plan.planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, ready)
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
			if staleErr != nil {
				t.Fatalf("create leftover plan folder: %v", staleErr)
			}
			if !tc.late && !errors.Is(second, dispatch.ErrPlanRunning) {
				t.Errorf("second session = %v, want %v", second, dispatch.ErrPlanRunning)
			}
			if !tc.late && !staleKept {
				t.Error("refused second session removed the leftover plan folder")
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
	for _, tc := range []struct{ mode, model string }{{"fail", "claude:m"}, {"killed", "claude:m"}, {"fail", "codex:m"}, {"killed", "codex:m"}} {
		mode := tc.mode
		t.Run(mode+" "+tc.model, func(t *testing.T) {
			r, c, dir, door := planFixture(t)
			if err := os.WriteFile(filepath.Join(dir, mode), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			err := (planCmd{Model: &tc.model}).planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, ready)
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
	err := (planCmd{}).planSession(context.Background(), r, c, agent.Backends(), noControl(t), door, true, dockerReady)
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
	control := noControl(t)
	if _, err := control.Update(func(c *config.Control) {
		*c = config.Control{Limits: map[string]config.Limit{"claude:weekly": {Model: "claude:a", Until: time.Now().Add(time.Hour)}}}
	}); err != nil {
		t.Fatal(err)
	}
	err := (planCmd{}).planSession(t.Context(), r, config.Containers{}, agent.Backends(), control, "", true, func(context.Context) error {
		t.Fatal("started a session")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "factory plan --model claude:b") {
		t.Fatalf("want alternative before cloning, got %v", err)
	}
}
