package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeRepo writes body as a repo's .factory/config.toml and returns the repo.
func writeRepo(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".factory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(RepoConfigPath(dir), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestModels(t *testing.T) {
	def := DefaultRepo().Models
	for _, c := range []struct {
		name, body string
		want       Models
	}{
		{"no models section", "[repo]\ndefault_branch = \"main\"\n", def},
		{"one model", "[models]\nreview = \"claude:claude-sonnet-5-5\"\n",
			func() Models { m := def; m.Review = ModelList{"claude:claude-sonnet-5-5"}; return m }()},
		{"a list of models", "[models]\nimplement = [\"claude:claude-opus-5-5\", \"claude:claude-fable-5-2\"]\nhelper = [\"claude:claude-haiku-5-5\"]\n",
			func() Models {
				m := def
				m.Implement, m.Helper = ModelList{"claude:claude-opus-5-5", "claude:claude-fable-5-2"}, ModelList{"claude:claude-haiku-5-5"}
				return m
			}()},
		{"backend claude", "[models]\nbackend = \"claude\"\n", def},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := LoadRepo(writeRepo(t, c.body))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.Models, c.want) {
				t.Errorf("got %+v, want %+v", r.Models, c.want)
			}
		})
	}
}

func TestModelsRejected(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"no provider", "[models]\nplan = \"opus\"\n", "models.plan"},
		{"no provider in a list", "[models]\nreview = [\"claude:claude-opus-5-5\", \"fable\"]\n", "models.review"},
		{"no model after the provider", "[models]\nhelper = \"claude:\"\n", "models.helper"},
		{"implement_retry", "[models]\nimplement_retry = \"claude-opus-5-5\"\n", "models.implement_retry"},
		{"empty list", "[models]\nimplement = []\n", "models.implement"},
		{"another backend", "[models]\nbackend = \"codex\"\n", "models.backend"},
		{"empty backend", "[models]\nbackend = \"\"\n", "models.backend"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadRepo(writeRepo(t, c.body))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}

func TestExampleConfigLoads(t *testing.T) {
	b, err := os.ReadFile("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := LoadRepo(writeRepo(t, string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Models, DefaultRepo().Models) {
		t.Errorf("the example's models %+v differ from the defaults %+v", r.Models, DefaultRepo().Models)
	}
}

// A control file written before limits were per provider still loads, with
// no limit.
func TestLoadControlOldLimit(t *testing.T) {
	p := ControlFile(filepath.Join(t.TempDir(), "state.json"))
	if err := os.WriteFile(string(p), []byte(`{"cap": 8, "paused": false, "limit_until": "2026-12-03T12:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Cap != 8 || len(c.LimitUntil) != 0 {
		t.Errorf("got %+v", c)
	}
}
