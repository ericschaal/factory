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

// The session's seed step leaves the relay's two pipes and the settings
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
	for _, p := range []string{relayRequests, relayResponses} {
		fi, err := os.Stat(filepath.Join(work, strings.TrimPrefix(p, WorkDir)))
		if err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
			t.Errorf("%s is not a named pipe: %v", p, err)
		}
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
	const id = "01234567-89ab-4cde-8f01-23456789abcd"
	transcript, err := TranscriptArgs(s, id, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{seed, transcript} {
		line := strings.Join(args, " ")
		if !strings.Contains(line, "--network none") || strings.Contains(line, HomeLabel) || strings.Contains(line, "type=bind") {
			t.Errorf("step: %s", line)
		}
	}
	if line := strings.Join(transcript, " "); !strings.Contains(line, "dst=/work,readonly") || !strings.HasSuffix(line, id+" subagents") {
		t.Errorf("transcript step: %s", line)
	}
	if _, err := TranscriptArgs(s, "*", false); err == nil {
		t.Error("a wildcard was taken for a session id")
	}
	if _, err := RelayRequestsArgs("some-container"); err == nil {
		t.Error("the relay reaches into a container that is not a run's")
	}
}

// The transcript step prints the session's own transcript, or its
// subagents', and nothing of another session.
func TestTranscriptScript(t *testing.T) {
	work := t.TempDir()
	const id, other = "01234567-89ab-4cde-8f01-23456789abcd", "11234567-89ab-4cde-8f01-23456789abcd"
	project := filepath.Join(work, strings.TrimPrefix(claudeConfigDir, WorkDir), "projects", "-work-repo")
	if err := os.MkdirAll(filepath.Join(project, id, "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{id + ".jsonl": "main\n", id + "/subagents/a.jsonl": "sub\n", other + ".jsonl": "other\n"} {
		if err := os.WriteFile(filepath.Join(project, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.ReplaceAll(transcriptScript, WorkDir, work)
	for which, want := range map[string]string{"session": "main\n", "subagents": "sub\n"} {
		out, err := exec.Command("sh", "-c", script, "sh", id, which).Output()
		if err != nil || string(out) != want {
			t.Errorf("%s: %q, %v; want %q", which, out, err, want)
		}
	}
}
