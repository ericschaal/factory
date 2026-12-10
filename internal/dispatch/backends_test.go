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
		{"second entry has none", config.ModelList{"claude:claude-opus-5-5", "agy:gemini-4-neon-xhigh"}, `models.implement: model "agy:gemini-4-neon-xhigh": no agent backend for provider "agy"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := defaultRepo()
			cfg.Models.Implement = c.implement
			d := New(&config.Global{Models: cfg.Models}, []*Repo{testRepo(&Repo{Name: "t"}, cfg)}, map[string]agent.Backend{"claude": &fakeBackend{}}, nil, nil)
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

// A pinned model must name a provider with a backend and a model id, so a
// label such as model:claude: fails to start instead of running on the
// backend's default model.
func TestBackendOfModel(t *testing.T) {
	for _, c := range []struct {
		name, model, wantID, wantErr string
	}{
		{"valid id", "claude:claude-opus-5-5", "claude-opus-5-5", ""},
		{"unknown provider", "agy:gemini-4-neon-xhigh", "", `model "agy:gemini-4-neon-xhigh": no agent backend for provider "agy"`},
		{"empty id", "claude:", "", `model "claude:": no model id`},
	} {
		t.Run(c.name, func(t *testing.T) {
			be := &fakeBackend{}
			d := New(&config.Global{}, nil, map[string]agent.Backend{"claude": be}, nil, nil)
			b, id, err := d.backend(c.model)
			if c.wantErr == "" {
				if err != nil || b != be || id != c.wantID {
					t.Fatalf("backend(%q) = %v, %q, %v; want the claude backend, %q", c.model, b, id, err, c.wantID)
				}
				return
			}
			if err == nil || err.Error() != c.wantErr {
				t.Fatalf("backend(%q) error = %v, want %q", c.model, err, c.wantErr)
			}
			if _, err := d.start(context.Background(), c.model, agent.Spec{}); err == nil || err.Error() != c.wantErr {
				t.Errorf("start(%q) error = %v, want %q", c.model, err, c.wantErr)
			}
			if len(be.specs) != 0 {
				t.Errorf("start(%q) launched %+v", c.model, be.specs)
			}
		})
	}
}

// The policy carries the providers the dispatcher has a backend for, so
// Decide never starts a run on another.
func TestPolicyBackends(t *testing.T) {
	r := testRepo(&Repo{Name: "t"}, defaultRepo())
	d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": &fakeBackend{}}, nil, nil)
	if got := d.policy(r).Backends; len(got) != 1 || !got["claude"] {
		t.Errorf("Backends = %v, want only claude", got)
	}
}
