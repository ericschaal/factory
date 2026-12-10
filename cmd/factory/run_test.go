package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/dispatch"
)

// factory run looks for the codex sign-in volume only when a repo names a
// codex model, and refuses to start without it, saying how to sign in.
func TestCodexSignedIn(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$*" >> ` + calls + `
case "$*" in *missing*) echo "Error response from daemon: get x: no such volume" >&2; exit 1 ;; esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	repo := func(review ...string) *dispatch.Repo {
		cfg := &config.Repo{Models: config.DefaultModels()}
		cfg.Models.Review = review
		return testRepo(&dispatch.Repo{}, cfg)
	}
	claude, codex := repo("claude:claude-opus-5-5"), repo("claude:claude-opus-5-5", "codex:gpt-5.5-codex")
	for name, c := range map[string]struct {
		volume string
		repos  []*dispatch.Repo
		err    string
		asked  bool
	}{
		"no codex model":          {volume: "missing-auth", repos: []*dispatch.Repo{claude}},
		"no repos":                {volume: "missing-auth"},
		"codex model, signed in":  {volume: "factory-codex-auth", repos: []*dispatch.Repo{claude, codex}, asked: true},
		"codex model, no sign-in": {volume: "missing-auth", repos: []*dispatch.Repo{claude, codex}, asked: true, err: "codex login --device-auth"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			err := codexSignedIn(t.Context(), container.Docker{}, c.volume, c.repos)
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err) || !strings.Contains(err.Error(), c.volume)) {
				t.Errorf("codexSignedIn = %v, want %q", err, c.err)
			}
			if _, err := os.Stat(calls); (err == nil) != c.asked {
				t.Errorf("docker asked: %v, want %v", err == nil, c.asked)
			}
		})
	}
}
