package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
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

func TestDigestAt(t *testing.T) {
	loc := time.FixedZone("TEST", 2*3600)
	day := time.Date(2026, time.May, 4, 12, 34, 56, 0, loc)

	for _, c := range []struct {
		name     string
		body     string
		wantOff  bool
		wantHour int
		wantMin  int
		wantBad  string
	}{
		{"missing uses default", "", false, 18, 0, ""},
		{"empty turns digest off", "digest_at = \"\"\n", true, 0, 0, ""},
		{"blank turns digest off", "digest_at = \"   \"\n", true, 0, 0, ""},
		{"valid HH:MM", "digest_at = \"18:00\"\n", false, 18, 0, ""},
		{"single-digit hour", "digest_at = \"6:00\"\n", false, 6, 0, ""},
		{"surrounding spaces", "digest_at = \" 18:00 \"\n", false, 18, 0, ""},
		{"malformed 12-hour", "digest_at = \"6pm\"\n", false, 0, 0, `"6pm"`},
		{"malformed hour 24", "digest_at = \"24:00\"\n", false, 0, 0, `"24:00"`},
		{"malformed with seconds", "digest_at = \"18:00:00\"\n", false, 0, 0, `"18:00:00"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			g, err := ReadGlobal(p)
			if c.wantBad != "" {
				if err == nil {
					t.Fatalf("ReadGlobal(%s) = nil, want error naming %s", p, c.wantBad)
				}
				msg := err.Error()
				for _, want := range []string{p, "digest_at", c.wantBad, "HH:MM"} {
					if !strings.Contains(msg, want) {
						t.Errorf("err = %q, want it to contain %q", msg, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadGlobal(%s) unexpected error: %v", p, err)
			}
			got, ok := g.DigestTime(day)
			if c.wantOff {
				if ok || !got.IsZero() {
					t.Errorf("DigestTime(%v) = (%v, %v), want (zero, false)", day, got, ok)
				}
				return
			}
			want := time.Date(day.Year(), day.Month(), day.Day(), c.wantHour, c.wantMin, 0, 0, loc)
			if !ok || !got.Equal(want) || got.Location() != loc {
				t.Errorf("DigestTime(%v) = (%v, %v), want (%v, true)", day, got, ok, want)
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
