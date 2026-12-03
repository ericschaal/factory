package dispatch

import (
	"context"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
)

// The dispatcher refuses to run with a configured model it has no backend
// for: every model of a list takes runs, so each would fail.
func TestRunRefusesModelWithoutBackend(t *testing.T) {
	for _, c := range []struct {
		name      string
		implement config.ModelList
		wantErr   string
	}{
		{"every provider has a backend", config.ModelList{"claude:claude-opus-5-5"}, ""},
		{"second entry has none", config.ModelList{"claude:claude-opus-5-5", "agy:gemini-4-neon-xhigh"}, `t: models.implement: model "agy:gemini-4-neon-xhigh": no agent backend for provider "agy"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.DefaultRepo()
			cfg.Models.Implement = c.implement
			d := New(&config.Global{}, []*Repo{{Name: "t", Cfg: cfg}}, map[string]agent.Backend{"claude": &fakeBackend{}}, nil, nil)
			err := d.checkBackends()
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("checkBackends: %v", err)
				}
				return
			}
			if err == nil || err.Error() != c.wantErr {
				t.Fatalf("checkBackends = %v, want %q", err, c.wantErr)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := d.Run(ctx); err == nil || !strings.Contains(err.Error(), "no agent backend") {
				t.Errorf("Run = %v, want the backend error", err)
			}
		})
	}
}
