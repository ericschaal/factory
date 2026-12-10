package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
)

// fakeDocker puts a docker on PATH that runs script, with the arguments
// it was called with appended to the file it returns.
func fakeDocker(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	body := "#!/bin/sh\necho \"$*\" >> " + calls + "\n" + script
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

// A login that ends on its own reports how; one whose container is still
// there was let go by Ctrl-C, so it is cancelled and its container removed.
func TestDockerAttached(t *testing.T) {
	for name, c := range map[string]struct {
		script  string
		err     string // in the error; "" for none
		removed bool
	}{
		"signed in": {script: "case \"$1\" in container) exit 1 ;; esac\nexit 0\n"},
		"failed":    {script: "case \"$1\" in container) exit 1 ;; esac\nexit 1\n", err: "exit status 1"},
		"Ctrl-C":    {script: "exit 0\n", err: "cancelled", removed: true},
	} {
		t.Run(name, func(t *testing.T) {
			calls := fakeDocker(t, c.script)
			err := dockerAttached(t.Context(), "factory-login-x", []string{"run", "x"})
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("dockerAttached = %v, want %q", err, c.err)
			}
			got, _ := os.ReadFile(calls)
			if removed := strings.Contains(string(got), "rm --force factory-login-x"); removed != c.removed {
				t.Errorf("removed: %v, want %v; calls:\n%s", removed, c.removed, got)
			}
		})
	}
}

// Claude's login prints a token; the one pasted is kept in its sign-in
// volume, where runs read it.
func TestLoginKeepsToken(t *testing.T) {
	stored := filepath.Join(t.TempDir(), "stored")
	calls := fakeDocker(t, "case \"$1\" in container) exit 1 ;; esac\ncase \"$*\" in *\"cat >\"*) cat > "+stored+" ;; esac\nexit 0\n")
	s, err := agent.SignInFor("claude", config.Containers{ClaudeAuthVolume: "claude-vol"})
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = stdin })
	if _, err := w.WriteString("sk-ant-oat01-abc\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if err := login(t.Context(), s, "img"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(stored); err != nil || string(got) != "sk-ant-oat01-abc\n" {
		t.Errorf("stored token = %q, %v", got, err)
	}
	got, _ := os.ReadFile(calls)
	if !strings.Contains(string(got), "src=claude-vol,dst=/factory/claude-auth") {
		t.Errorf("token not stored in the volume; calls:\n%s", got)
	}
}

// A token in the old file moves into the volume when the volume is not
// there yet, and stays put when it is.
func TestMoveLegacyToken(t *testing.T) {
	for name, c := range map[string]struct {
		volume string
		moved  bool
	}{
		"no volume yet": {volume: "missing", moved: true},
		"volume there":  {volume: "claude-vol"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			file := config.LegacyClaudeTokenFile()
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("CLAUDE_CODE_OAUTH_TOKEN=sk-old\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stored := filepath.Join(home, "stored")
			fakeDocker(t, "case \"$*\" in \"volume inspect\"*missing*) echo \"no such volume\" >&2; exit 1 ;; *\"cat >\"*) cat > "+stored+" ;; esac\n")
			s, err := agent.SignInFor("claude", config.Containers{ClaudeAuthVolume: c.volume})
			if err != nil {
				t.Fatal(err)
			}
			if err := moveLegacyToken(t.Context(), s, "img", io.Discard); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(stored)
			if moved := err == nil; moved != c.moved || moved && string(got) != "sk-old\n" {
				t.Errorf("stored %q (%v), want moved %v", got, err, c.moved)
			}
		})
	}
}
