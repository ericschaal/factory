package container

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The session's seed step leaves the relay's control pipe and the settings
// that open Claude Code straight into the conversation: onboarding done,
// the clone trusted, and no screen to confirm the permission mode.
func TestSessionSeed(t *testing.T) {
	if _, err := exec.LookPath("mkfifo"); err != nil {
		t.Skip("mkfifo not on PATH")
	}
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
	for _, args := range [][]string{seed, transcript} {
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
