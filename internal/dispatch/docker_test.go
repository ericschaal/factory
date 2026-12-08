package dispatch

import (
	"reflect"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
)

// A run's container gets its own provider's sign-in and no other's.
func TestSignIn(t *testing.T) {
	w := &DockerWorkspace{ClaudeEnvFile: "/cfg/claude", AgyAuth: "agy-vol", CodexAuth: "codex-vol"}
	for provider, want := range map[string]agent.Container{
		"claude": {EnvFile: "/cfg/claude"},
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
