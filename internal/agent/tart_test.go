package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/tart"
)

func TestTartProviderHandoff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_TOKEN", "host-only")
	for bin, script := range map[string]string{
		"docker": `case "$1" in
  volume) test "$2" = inspect ;;
  run) case "$*" in *"--network none"*"readonly"*) echo dedicated-sign-in ;; *) exit 2 ;; esac ;;
  *) exit 2 ;;
esac`,
		"tart": `test "$1" = exec
test -z "${GH_TOKEN:-}"
case "$*" in *dedicated-sign-in*) exit 3 ;; esac
case "$*" in
  *"test -d /work/repo/.git") ;;
  *"tar -C /factory/plugin"*) cat >"$HOME/plugin.tar" ;;
  *" -i guest "*) test "$(cat)" = dedicated-sign-in ;;
  *"cd /work/repo"*) echo "$*" ;;
  *) exit 2 ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(dir, bin), []byte("#!/bin/sh\nset -eu\n"+script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, provider := range Providers {
		t.Run(provider, func(t *testing.T) {
			c := &Container{VM: &tart.Machine{Name: "guest", Network: "helper"},
				CodexAuth: "codex-vol", ClaudeAuth: "claude-vol", AgyAuth: "agy-vol"}
			s := Spec{Container: c, Dir: "/work/repo", PluginDir: t.TempDir(), LogPath: filepath.Join(t.TempDir(), "run.log")}
			parse := func(string, *agentrun.Result, time.Time) {}
			run, err := startVM(t.Context(), provider, s, []string{provider, workspaceNote(s)}, nil, parse)
			if err != nil {
				t.Fatal(err)
			}
			if res := run.Wait(); res.ExitCode != 0 || res.Err != nil {
				t.Fatalf("exit %d: %v", res.ExitCode, res.Err)
			}
			b, err := os.ReadFile(s.LogPath)
			if err != nil || !strings.Contains(string(b), provider+" You run in a private macOS VM") || strings.Contains(string(b), "dedicated-sign-in") {
				t.Errorf("guest invocation %q: %v", b, err)
			}
		})
	}
}
