package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestModels(t *testing.T) {
	def := DefaultModels()
	for _, c := range []struct {
		name, body string
		want       Models
	}{
		{"no models section", "repo_cap = 2\n", def},
		{"one model", "[models]\nreview = \"claude:claude-sonnet-5-5\"\n",
			func() Models { m := def; m.Review = ModelList{"claude:claude-sonnet-5-5"}; return m }()},
		{"a list of models", "[models]\nimplement = [\"claude:claude-opus-5-5\", \"claude:claude-fable-5-2\"]\nhelper = [\"claude:claude-haiku-5-5\"]\n",
			func() Models {
				m := def
				m.Implement, m.Helper = ModelList{"claude:claude-opus-5-5", "claude:claude-fable-5-2"}, ModelList{"claude:claude-haiku-5-5"}
				return m
			}()},
		{"backend claude", "[models]\nbackend = \"claude\"\n", def},
		{"an effort", "[models]\nreview = [\"claude:claude-opus-5-5@high\", \"codex:gpt-6.2-sol@xhigh\", \"agy:gemini-4-neon@high\"]\n",
			func() Models {
				m := def
				m.Review = ModelList{"claude:claude-opus-5-5@high", "codex:gpt-6.2-sol@xhigh", "agy:gemini-4-neon@high"}
				return m
			}()},
		{"refine, audit and retro left out take plan", "[models]\nplan = [\"claude:claude-sonnet-5-5\", \"codex:gpt-5.5-codex\"]\n",
			func() Models {
				m := def
				m.Plan = ModelList{"claude:claude-sonnet-5-5", "codex:gpt-5.5-codex"}
				m.Refine, m.Audit, m.Retro = m.Plan, m.Plan, m.Plan
				return m
			}()},
		{"a set refine is kept", "[models]\nplan = \"claude:claude-sonnet-5-5\"\nrefine = [\"agy:gemini-4-neon-high\", \"claude:claude-opus-5-5\"]\n",
			func() Models {
				m := def
				m.Plan = ModelList{"claude:claude-sonnet-5-5"}
				m.Refine, m.Audit, m.Retro = ModelList{"agy:gemini-4-neon-high", "claude:claude-opus-5-5"}, m.Plan, m.Plan
				return m
			}()},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, err := readConfig(t, c.body)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(g.Models, c.want) {
				t.Errorf("got %+v, want %+v", g.Models, c.want)
			}
		})
	}
}

func TestModelsRejected(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"no provider", "[models]\nplan = \"opus\"\n", "models.plan"},
		{"no provider in a list", "[models]\nreview = [\"claude:claude-opus-5-5\", \"fable\"]\n", "models.review"},
		{"no model after the provider", "[models]\nhelper = \"claude:\"\n", "models.helper"},
		{"implement_advanced", "[models]\nimplement_advanced = \"claude-opus-5-5\"\n", "models.implement_advanced"},
		{"retro", "[models]\nretro = \"gemini\"\n", "models.retro"},
		{"an empty refine", "[models]\nrefine = []\n", "models.refine: no model"},
		{"an empty audit", "[models]\naudit = []\n", "models.audit: no model"},
		{"an empty retro", "[models]\nretro = []\n", "models.retro: no model"},
		{"implement_retry renamed", "[models]\nimplement_retry = \"claude:claude-opus-5-5\"\n", "unknown key models.implement_retry"},
		{"empty list", "[models]\nimplement = []\n", "models.implement"},
		{"an effort the provider does not take", "[models]\nreview = \"codex:gpt-6.2-sol@minimal\"\n", "codex takes the efforts"},
		{"an effort agy does not take", "[models]\nimplement = \"agy:gemini-4-neon@extreme\"\n", "agy takes the efforts"},
		{"an empty effort", "[models]\nplan = \"claude:claude-opus-5-5@\"\n", "claude takes the efforts"},
		{"another backend", "[models]\nbackend = \"codex\"\n", "models.backend"},
		{"empty backend", "[models]\nbackend = \"\"\n", "models.backend"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := readConfig(t, c.body)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}

func TestModelsUses(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*Models)
		want bool
	}{
		"defaults":         {edit: func(*Models) {}},
		"first of a list":  {edit: func(m *Models) { m.Review = ModelList{"codex:gpt-5.5-codex", "claude:claude-opus-5-5"} }, want: true},
		"later in a list":  {edit: func(m *Models) { m.Implement = ModelList{"claude:claude-opus-5-5", "codex:gpt-5.5-codex"} }, want: true},
		"helper":           {edit: func(m *Models) { m.Helper = ModelList{"codex:gpt-5.5-codex"} }, want: true},
		"codex in a model": {edit: func(m *Models) { m.Plan = ModelList{"claude:codex"} }},
	} {
		t.Run(name, func(t *testing.T) {
			m := DefaultModels()
			c.edit(&m)
			if got := m.Uses("codex"); got != c.want {
				t.Errorf("Uses(codex) = %v, want %v", got, c.want)
			}
		})
	}
}
