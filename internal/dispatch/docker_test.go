package dispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/container"
)

// A run's container gets its own provider's sign-in and no other's.
func TestSignIn(t *testing.T) {
	w := &DockerWorkspace{ClaudeAuth: "claude-vol", AgyAuth: "agy-vol", CodexAuth: "codex-vol"}
	for provider, want := range map[string]agent.Container{
		"claude": {ClaudeAuth: "claude-vol"},
		"agy":    {AgyAuth: "agy-vol"},
		"codex":  {CodexAuth: "codex-vol"},
		"other":  {},
	} {
		t.Run(provider, func(t *testing.T) {
			var c agent.Container
			w.signIn(&c, provider)
			if !reflect.DeepEqual(c, want) {
				t.Errorf("got %+v, want %+v", c, want)
			}
		})
	}
}

// fakeDocker is a docker CLI that logs each command's arguments, one line
// each, to $FAKE_LOG, fails a build of the tag $FAKE_FAIL and, when
// $FAKE_FAIL_PRUNE is set, every prune.
const fakeDocker = `#!/bin/sh
echo "$*" >> "$FAKE_LOG"
case "$*" in
  "build "*"--tag $FAKE_FAIL "*) echo "the build failed" >&2; exit 1 ;;
  image\ inspect*)
    if [ -n "$FAKE_MISSING" ] && [ -f "$FAKE_MISSING" ]; then
      rm "$FAKE_MISSING"
      exit 1
    fi ;;
  "build "*" BASE="*) printf 'sha256:%064d\n' 2 ;;
  "build "*) printf 'sha256:%064d\n' 1 ;;
  *" prune "*) [ -n "$FAKE_FAIL_PRUNE" ] && { echo "the prune failed" >&2; exit 1; } ;;
esac
exit 0
`

// Sweep, at the dispatcher's start, prunes old build cache and dangling
// images after it makes sure of the network; a failed prune is logged and
// does not fail it.
func TestSweepPrunes(t *testing.T) {
	for name, fail := range map[string]bool{"ok": false, "prune fails": true} {
		t.Run(name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "docker")
			if err := os.WriteFile(bin, []byte(fakeDocker), 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(t.TempDir(), "log")
			env := []string{"FAKE_LOG=" + log}
			if fail {
				env = append(env, "FAKE_FAIL_PRUNE=1")
			}
			var logged []string
			w := &DockerWorkspace{Docker: container.Docker{Bin: bin, Env: env}, Home: "/factory/home",
				Logf: func(format string, a ...any) { logged = append(logged, fmt.Sprintf(format, a...)) }}
			if err := w.Sweep(context.Background()); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			var cmds []string
			for line := range strings.Lines(string(b)) {
				if f := strings.Fields(line); len(f) > 1 && (f[0] == "network" || f[1] == "prune") {
					cmds = append(cmds, strings.Join(f[:2], " "))
				}
			}
			want := []string{"network ls", "network create", "builder prune", "image prune"}
			if !reflect.DeepEqual(cmds, want) {
				t.Errorf("docker ran %q, want %q", cmds, want)
			}
			if !strings.Contains(string(b), "builder prune --force --filter until=") {
				t.Errorf("the build cache prune has no age filter:\n%s", b)
			}
			if wantLogged := map[bool]int{false: 0, true: 2}[fail]; len(logged) != wantLogged {
				t.Errorf("logged %q, want %d lines", logged, wantLogged)
			}
			for _, l := range logged {
				if !strings.Contains(l, "the prune failed") {
					t.Errorf("log %q does not say why", l)
				}
			}
		})
	}
}
