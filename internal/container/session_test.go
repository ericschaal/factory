package container

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

// The session's seed step leaves the relay's control pipe and the settings
// that open Claude Code straight into the conversation: onboarding done,
// the clone trusted, and no screen to confirm the permission mode.
func TestSessionSeed(t *testing.T) {
	needTools(t, "sh", "mkdir", "rm", "mkfifo")
	work := t.TempDir()
	script := strings.ReplaceAll(sessionSeedScript, WorkDir, work)
	if out, err := exec.Command("sh", "-c", script, "sh", SessionClaudeJSON, SessionSettingsJSON).CombinedOutput(); err != nil {
		t.Fatalf("seed: %v\n%s", err, out)
	}
	if fi, err := os.Stat(filepath.Join(work, strings.TrimPrefix(relayConnect, WorkDir))); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("%s is not a named pipe: %v", relayConnect, err)
	}
	config := filepath.Join(work, strings.TrimPrefix(claudeConfigDir, WorkDir))
	var state struct {
		HasCompletedOnboarding bool
		Projects               map[string]struct{ HasTrustDialogAccepted bool }
	}
	b, err := os.ReadFile(filepath.Join(config, ".claude.json"))
	if err != nil || json.Unmarshal(b, &state) != nil {
		t.Fatalf(".claude.json %q: %v", b, err)
	}
	if !state.HasCompletedOnboarding || !state.Projects[RepoDir].HasTrustDialogAccepted {
		t.Errorf(".claude.json %s: first-run or folder-trust screen left on", b)
	}
	var settings struct{ SkipDangerousModePermissionPrompt bool }
	b, err = os.ReadFile(filepath.Join(config, "settings.json"))
	if err != nil || json.Unmarshal(b, &settings) != nil || !settings.SkipDangerousModePermissionPrompt {
		t.Errorf("settings.json %q, %v: the permission-mode screen is left on", b, err)
	}
}

// needTools skips the test when one of tools, which its script runs, is
// missing.
func needTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
}

// A live Codex session's home holds the sign-in, private to it, and marks
// the clone trusted, and its system folder is there to be mounted.
func TestCodexSessionSeed(t *testing.T) {
	needTools(t, "sh", "jq", "mkdir", "rm", "cp", "mv", "chmod", "chown", "date")
	work, auth := t.TempDir(), t.TempDir()
	const signIn = `{"tokens":{"refresh_token":"r"},"last_refresh":"2026-12-30T12:00:00Z"}`
	if err := os.WriteFile(filepath.Join(auth, "auth.json"), []byte(signIn), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(work, CodexHome)
	owner := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	if out, err := exec.Command("sh", "-c", codexSeedScript, "sh", auth, home, owner).CombinedOutput(); err != nil {
		t.Fatalf("seed: %v\n%s", err, out)
	}
	args, err := CodexSessionSeedArgs(Step{RunID: "app.plan", Image: "img", Limits: Limits{CPUs: 1, Memory: "1g", PIDs: 10}, Deadline: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	step := args[slices.Index(args, "sh"):]
	step[2] = strings.ReplaceAll(step[2], WorkDir, work)
	if out, err := exec.Command(step[0], step[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("session seed: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(home, "auth.json")); err != nil || string(b) != signIn {
		t.Errorf("auth.json %q, %v", b, err)
	}
	var config struct {
		Projects map[string]struct {
			TrustLevel string `toml:"trust_level"`
		}
	}
	if _, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &config); err != nil || config.Projects[RepoDir].TrustLevel != "trusted" {
		t.Errorf("config.toml %+v, %v; want %s trusted", config, err, RepoDir)
	}
	if fi, err := os.Stat(filepath.Join(work, CodexSystem)); err != nil || !fi.IsDir() {
		t.Errorf("no folder to mount at %s: %v", CodexSystemTarget, err)
	}
}

// The command starts with its requirements in place, whatever they hold.
func TestWithCodexRequirements(t *testing.T) {
	needTools(t, "sh", "cat")
	dir := t.TempDir()
	const requirements = "[a]\nb = \"$(c) 100%\"\n"
	cmd := WithCodexRequirements(requirements, "cat", filepath.Join(dir, "requirements.toml"))
	cmd[2] = strings.ReplaceAll(cmd[2], CodexSystemTarget, dir)
	if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil || string(out) != requirements {
		t.Errorf("the command found %q, %v; want %q", out, err, requirements)
	}
}

// The step prints every thread's file, archived ones too, each ending in a
// line break though its writer was killed, and nothing else in the home.
func TestCodexTranscriptScript(t *testing.T) {
	needTools(t, "sh", "find", "sort", "cat")
	work := t.TempDir()
	run := func() string {
		out, err := exec.Command("sh", "-c", strings.ReplaceAll(codexTranscriptScript, WorkDir, work)).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := run(); got != "" {
		t.Errorf("no session: %q", got)
	}
	for name, text := range map[string]string{"sessions/2026/12/30/rollout-b.jsonl": "b", "sessions/2026/12/29/rollout-a.jsonl": "a\n",
		"archived_sessions/rollout-c.jsonl": "c\n", "auth.json": "secret", "sessions/2026/12/30/other.jsonl": "other"} {
		f := filepath.Join(work, CodexHome, name)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(work, CodexHome, "auth.json"), filepath.Join(work, CodexHome, "sessions", "rollout-link.jsonl")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(run()); !slices.Equal(got, []string{"c", "a", "b"}) {
		t.Errorf("transcript %q, want each thread's lines apart", got)
	}
}

// The session's steps run with no network and, for a session with no
// factory home, without the label a dispatcher's sweep selects on; the
// transcript leaves read-only, as a stream, for a session id only.
func TestSessionSteps(t *testing.T) {
	s := Step{RunID: "app.plan", Image: "img", Limits: Limits{CPUs: 1, Memory: "1g", PIDs: 10}, Deadline: time.Minute}
	seed, err := SessionSeedArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	transcript, err := TranscriptArgs(s, true)
	if err != nil {
		t.Fatal(err)
	}
	codexSeed, err := CodexSessionSeedArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	codexTranscript, err := CodexTranscriptArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	if line := strings.Join(codexTranscript, " "); !strings.Contains(line, "dst=/work,readonly") {
		t.Errorf("codex transcript step: %s", line)
	}
	for _, args := range [][]string{seed, transcript, codexSeed, codexTranscript} {
		line := strings.Join(args, " ")
		if !strings.Contains(line, "--network none") || strings.Contains(line, HomeLabel) || strings.Contains(line, "type=bind") {
			t.Errorf("step: %s", line)
		}
	}
	if line := strings.Join(transcript, " "); !strings.Contains(line, "dst=/work,readonly") || !strings.HasSuffix(line, " subagents") {
		t.Errorf("transcript step: %s", line)
	}
	if _, err := RelayListenArgs("some-container"); err == nil {
		t.Error("the relay reaches into a container that is not a run's")
	}
	const name = "factory-app.plan-agent-00000000"
	for _, conn := range []string{"", "1; rm -rf /", "../x", "12345678901"} {
		if _, err := RelayInArgs(name, conn); err == nil {
			t.Errorf("connection %q, which the container names, reached a command line", conn)
		}
		if _, err := RelayCloseArgs(name, conn); err == nil {
			t.Errorf("connection %q, which the container names, reached a command line", conn)
		}
		if _, err := RelayOutArgs(name, conn); err == nil {
			t.Errorf("connection %q, which the container names, reached a command line", conn)
		}
	}
}

// The transcript step prints every session's transcript in the volume, a
// session that went on under a new id after /clear included, or every
// session's subagents'.
func TestTranscriptScript(t *testing.T) {
	needTools(t, "sh", "cat")
	work := t.TempDir()
	const id, cleared = "01234567-89ab-4cde-8f01-23456789abcd", "11234567-89ab-4cde-8f01-23456789abcd"
	project := filepath.Join(work, strings.TrimPrefix(claudeConfigDir, WorkDir), "projects", "-work-repo")
	for _, session := range []string{id, cleared} {
		if err := os.MkdirAll(filepath.Join(project, session, "subagents"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{id + ".jsonl": "main\n", id + "/subagents/a.jsonl": "sub\n",
		cleared + ".jsonl": "after clear\n", cleared + "/subagents/b.jsonl": "sub after clear\n"} {
		if err := os.WriteFile(filepath.Join(project, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.ReplaceAll(transcriptScript, WorkDir, work)
	for which, want := range map[string]string{"sessions": "main\nafter clear\n", "subagents": "sub\nsub after clear\n"} {
		out, err := exec.Command("sh", "-c", script, "sh", which).Output()
		if err != nil || string(out) != want {
			t.Errorf("%s: %q, %v; want %q", which, out, err, want)
		}
	}
}
