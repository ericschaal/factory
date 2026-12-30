package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// readConfig writes body as the config file and reads it.
func readConfig(t *testing.T, body string) (*Global, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return ReadGlobal(p)
}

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

// A key the config has no field for fails the load and is named, rather than
// being dropped: keys of the per-repo file the config replaced among them.
func TestUnknownKeyRejected(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"top level", "repo_kap = 3\n", "unknown key repo_kap"},
		{"in a section", "[models]\nplann = \"claude:claude-opus-5-5\"\n", "unknown key models.plann"},
		{"unknown section", "[modles]\nplan = \"claude:claude-opus-5-5\"\n", "unknown key modles"},
		{"the old review section", "[review]\nmax_rounds = 2\n", "unknown key review"},
		{"a repo's setup", "[[repo]]\npath = \"/r\"\nsetup = \"npm ci\"\n", "unknown key repo.setup"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := readConfig(t, c.body)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestCaps(t *testing.T) {
	for _, c := range []struct {
		name, body    string
		cap, repoCap  int
		wantErrSubstr string
	}{
		{"defaults", "", 1, 1, ""},
		{"set", "cap = 10\nrepo_cap = 3\n", 10, 3, ""},
		{"cap 0 stops new runs", "cap = 0\n", 0, 1, ""},
		{"negative cap", "cap = -1\n", 0, 0, "cap"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, err := readConfig(t, c.body)
			if c.wantErrSubstr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErrSubstr) {
					t.Errorf("err = %v, want one naming %s", err, c.wantErrSubstr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if g.Cap != c.cap || g.RepoCap != c.repoCap {
				t.Errorf("cap %d, repo_cap %d; want %d, %d", g.Cap, g.RepoCap, c.cap, c.repoCap)
			}
		})
	}
}

func TestRepo(t *testing.T) {
	g, err := readConfig(t, "[models]\nplan = \"claude:m\"\n\n[[repo]]\npath = \"/src/a\"\ntest = \"make check\"\n\n[[repo]]\npath = \"/src/b\"\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path, test, wantErr string
	}{
		{"registered", "/src/a/", "make check", ""},
		{"no test command", "/src/b", "", "no test command"},
		{"not registered", "/src/c", "", "not registered"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := g.Repo(c.path)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Errorf("err = %v, want one with %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r.Test != c.test || r.Models.Plan.First() != "claude:m" {
				t.Errorf("got %+v", r)
			}
		})
	}
}

func TestGlobalUnknownKeyRejected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FACTORY_HOME", home)
	body := "repo_kap = 2\n" + globalTemplate
	if err := os.WriteFile(GlobalPath(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGlobal(); err == nil || !strings.Contains(err.Error(), "unknown key") || !strings.Contains(err.Error(), "repo_kap") {
		t.Errorf("err = %v, want one naming repo_kap", err)
	}
}

// The template loads, and a repo AddRepo appends to it is registered with
// its test command; adding it again changes nothing.
func TestGlobalTemplateLoads(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	if _, err := LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		added, err := AddRepo("/tmp/some-repo", "make check")
		if err != nil {
			t.Fatal(err)
		}
		if added != want {
			t.Errorf("add %d: added %v, want %v", i, added, want)
		}
	}
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	r, err := g.Repo("/tmp/some-repo")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Repos) != 1 || r.Test != "make check" || !reflect.DeepEqual(r.Models, DefaultModels()) {
		t.Errorf("repos %+v, repo %+v", g.Repos, r)
	}
}

func TestGlobalContainers(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	t.Setenv("HOME", "/home/x")
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	want := Containers{Mirrors: "/home/x/.factory/mirrors", ClaudeAuthVolume: "factory-claude-auth",
		AgyAuthVolume: "factory-agy-gemini", CodexAuthVolume: "factory-codex-auth", CPUs: 4, Memory: "8g", PIDs: 4096}
	if g.Containers != want {
		t.Errorf("defaults %+v, want %+v", g.Containers, want)
	}
	body := strings.Replace(globalTemplate, "[containers]\n", "[containers]\ncpus = 2.5\nmirrors = \"/m\"\n", 1)
	if err := os.WriteFile(GlobalPath(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if g, err = LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	if g.Containers.CPUs != 2.5 || g.Containers.Mirrors != "/m" || g.Containers.Memory != "8g" {
		t.Errorf("containers %+v", g.Containers)
	}
}

func TestExampleConfigLoads(t *testing.T) {
	g, err := ReadGlobal("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g.Models, DefaultModels()) {
		t.Errorf("the example's models %+v differ from the defaults %+v", g.Models, DefaultModels())
	}
	if _, err := g.Repo("/path/to/repo"); err != nil {
		t.Error(err)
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
