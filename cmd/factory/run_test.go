package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/config"
)

// checkSignIns asks each provider's CLI in a container whether it is
// signed in, and fails naming the `factory login` of each that is not.
func TestCheckSignIns(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	// A fake docker: a volume named missing does not exist, a CLI run with
	// a volume or token file named lapsed says it is not signed in, and
	// docker itself fails a run with a volume named broken.
	script := `#!/bin/sh
echo "$*" >> ` + calls + `
case "$*" in
  "volume inspect"*missing*) echo "Error response from daemon: get x: no such volume" >&2; exit 1 ;;
  run*lapsed*) exit 1 ;;
  run*broken*) echo "docker: Error response from daemon: Conflict." >&2; exit 125 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("CLAUDE_CODE_OAUTH_TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lapsed := filepath.Join(dir, "lapsed-token")
	if err := os.WriteFile(lapsed, []byte("CLAUDE_CODE_OAUTH_TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok := config.Containers{ClaudeEnvFile: token, AgyAuthVolume: "agy", CodexAuthVolume: "codex"}
	for name, c := range map[string]struct {
		cfg       config.Containers
		providers []string
		err       []string // each in the error; none for no error
		ran       bool     // a CLI was asked
	}{
		"none used":     {cfg: ok},
		"all signed in": {cfg: ok, providers: []string{"claude", "agy", "codex"}, ran: true},
		"no token file": {cfg: config.Containers{ClaudeEnvFile: filepath.Join(dir, "none")}, providers: []string{"claude"}, err: []string{"factory login claude"}},
		"token lapsed":  {cfg: config.Containers{ClaudeEnvFile: lapsed}, providers: []string{"claude"}, ran: true, err: []string{"factory login claude"}},
		"docker failed": {cfg: config.Containers{CodexAuthVolume: "broken"}, providers: []string{"codex"}, ran: true,
			err: []string{"factory login codex", "could not ask its CLI", "Conflict"}},
		"no codex volume": {cfg: config.Containers{CodexAuthVolume: "missing"}, providers: []string{"codex"}, err: []string{"factory login codex"}},
		"agy volume lapsed": {cfg: config.Containers{AgyAuthVolume: "lapsed", CodexAuthVolume: "missing"}, providers: []string{"agy", "codex"}, ran: true,
			err: []string{"factory login agy", "factory login codex"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			err := checkSignIns(t.Context(), c.cfg, "factory-repo-x", c.providers, io.Discard)
			if len(c.err) == 0 && err != nil {
				t.Errorf("checkSignIns = %v, want no error", err)
			}
			for _, want := range c.err {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("checkSignIns = %v, want it to name %q", err, want)
				}
			}
			got, _ := os.ReadFile(calls)
			if ran := strings.Contains(string(got), "run --rm --init"); ran != c.ran {
				t.Errorf("a CLI was asked: %v, want %v; docker calls:\n%s", ran, c.ran, got)
			}
		})
	}
}
