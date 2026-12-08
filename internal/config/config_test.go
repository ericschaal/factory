package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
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
		{"implement_advanced", "[models]\nimplement_advanced = \"claude-opus-5-5\"\n", "models.implement_advanced"},
		{"implement_retry renamed", "[models]\nimplement_retry = \"claude:claude-opus-5-5\"\n", "unknown key models.implement_retry"},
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

// A key the config has no field for fails the load and is named, rather than
// being dropped.
func TestUnknownKeyRejected(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"top level", "max_runz = 3\n", "unknown key max_runz"},
		{"in a section", "[review]\nmax_roundz = 2\n", "unknown key review.max_roundz"},
		{"unknown section", "[modles]\nplan = \"claude:claude-opus-5-5\"\n", "unknown key modles"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadRepo(writeRepo(t, c.body))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestGlobalUnknownKeyRejected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FACTORY_HOME", home)
	body := globalTemplate + "repo_kap = 2\n"
	if err := os.WriteFile(GlobalPath(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGlobal(); err == nil || !strings.Contains(err.Error(), "unknown key") || !strings.Contains(err.Error(), "repo_kap") {
		t.Errorf("err = %v, want one naming repo_kap", err)
	}
}

func TestGlobalTemplateLoads(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	if _, err := LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	if _, err := AddRepo("/tmp/some-repo"); err != nil {
		t.Fatal(err)
	}
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Repos) != 1 {
		t.Errorf("repos = %+v, want one", g.Repos)
	}
}

func TestGlobalContainers(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	t.Setenv("HOME", "/home/x")
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	want := Containers{Mirrors: "/home/x/.factory/mirrors", ClaudeEnvFile: "/home/x/.config/factory/claude-oauth-token",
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
	if c.Cap != 8 || len(c.Limits) != 0 {
		t.Errorf("got %+v", c)
	}
}

// A control file written when limits were keyed by provider still loads:
// each is a limit on the whole provider, with no model.
func TestLoadControlProviderLimits(t *testing.T) {
	p := ControlFile(filepath.Join(t.TempDir(), "state.json"))
	if err := os.WriteFile(string(p), []byte(`{"cap": 2, "paused": false, "limits": {"claude": "2026-12-03T12:00:00Z", "agy": "2026-12-03T13:00:00Z"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Limit{
		"claude": {Until: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)},
		"agy":    {Until: time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)},
	}
	if !reflect.DeepEqual(c.Limits, want) {
		t.Errorf("limits %+v, want %+v", c.Limits, want)
	}
}

// A limit keeps its scope, reset, model and quota's models through the file.
func TestControlLimitRoundTrip(t *testing.T) {
	p := ControlFile(filepath.Join(t.TempDir(), "state.json"))
	want := map[string]Limit{"agy:Gemini Models": {Until: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC), Model: "agy:gemini-4-neon-low", Models: []string{"gemini-4-neon", "gemini-4-carbon"}}}
	if _, err := p.Update(func(c *Control) { c.Limits = want }); err != nil {
		t.Fatal(err)
	}
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Limits, want) {
		t.Errorf("limits %+v, want %+v", c.Limits, want)
	}
}

// Concurrent updates from goroutines lose no write.
func TestUpdateControlConcurrent(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	if _, err := UpdateControl(func(c *Control) { *c = Control{} }); err != nil {
		t.Fatal(err)
	}
	const n = 50
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := UpdateControl(func(c *Control) { c.Cap++ })
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	c, err := LoadControl()
	if err != nil {
		t.Fatal(err)
	}
	if c.Cap != n {
		t.Errorf("cap %d after %d updates", c.Cap, n)
	}
}

// An update whose change panics or whose save fails releases the lock, so the
// next update does not block.
func TestUpdateControlReleasesLock(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"panic": func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			_, _ = UpdateControl(func(*Control) { panic("boom") })
		},
		"save fails": func(t *testing.T) {
			// A directory in the temp file's place makes writing it fail.
			tmp := string(DefaultControl()) + ".tmp"
			if err := os.MkdirAll(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
			_, err := UpdateControl(func(*Control) {})
			if err == nil || !strings.Contains(err.Error(), tmp) {
				t.Errorf("got %v, want an error writing %s", err, tmp)
			}
			if err := os.Remove(tmp); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("FACTORY_HOME", t.TempDir())
			fail(t)
			done := make(chan error, 1)
			go func() {
				_, err := UpdateControl(func(c *Control) { c.Cap = 3 })
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("next update still waits for the lock")
			}
		})
	}
}

// updateChildEnv makes TestUpdateControlChild run, as a child of
// TestUpdateControlProcesses.
const updateChildEnv = "FACTORY_TEST_UPDATE_CHILD"

// Updates from other processes and from this one, on the same file, lose no
// write.
func TestUpdateControlProcesses(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	if _, err := UpdateControl(func(c *Control) { *c = Control{} }); err != nil {
		t.Fatal(err)
	}
	const procs, each = 3, 20
	var wg sync.WaitGroup
	for range procs {
		cmd := exec.Command(os.Args[0], "-test.run=^TestUpdateControlChild$")
		cmd.Env = append(os.Environ(), updateChildEnv+"="+strconv.Itoa(each))
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child: %v\n%s", err, out)
			}
		}()
	}
	for range each {
		if _, err := UpdateControl(func(c *Control) { c.Cap++ }); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	c, err := LoadControl()
	if err != nil {
		t.Fatal(err)
	}
	if want := (procs + 1) * each; c.Cap != want {
		t.Errorf("cap %d after %d updates", c.Cap, want)
	}
}

// TestUpdateControlChild increments the cap $FACTORY_TEST_UPDATE_CHILD times
// when TestUpdateControlProcesses starts it; otherwise it skips.
func TestUpdateControlChild(t *testing.T) {
	n, err := strconv.Atoi(os.Getenv(updateChildEnv))
	if err != nil {
		t.Skip("run by TestUpdateControlProcesses")
	}
	for range n {
		if _, err := UpdateControl(func(c *Control) { c.Cap++ }); err != nil {
			t.Fatal(err)
		}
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
			m := DefaultRepo().Models
			c.edit(&m)
			if got := m.Uses("codex"); got != c.want {
				t.Errorf("Uses(codex) = %v, want %v", got, c.want)
			}
		})
	}
}
