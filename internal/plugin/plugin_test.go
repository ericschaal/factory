package plugin

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	factory "github.com/ericschaal/factory"
)

// writeFile writes content to path, creating its directories.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMaterializeWritesEmbeddedPlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FACTORY_HOME", home)
	stale := filepath.Join(home, "plugin", "repo", "stale.txt")
	writeFile(t, stale, "left from an earlier run")

	dir, err := Materialize("repo", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "plugin", "repo"); dir != want {
		t.Errorf("dir = %q, want %q", dir, want)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale file survived: %v", err)
	}
	n := 0
	err = fs.WalkDir(factory.Plugin, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		want, err := factory.Plugin.ReadFile(p)
		if err != nil {
			return err
		}
		if got := readFile(t, filepath.Join(dir, p)); got != string(want) {
			t.Errorf("%s differs from the embedded file", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("embedded plugin has no files")
	}
}

func TestMaterializeOverridesSkills(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	repo := t.TempDir()
	skills := filepath.Join(repo, ".factory", "skills")
	writeFile(t, filepath.Join(skills, "review-pr", "SKILL.md"), "repo review")
	writeFile(t, filepath.Join(skills, "review-pr", "extra", "notes.md"), "notes")
	writeFile(t, filepath.Join(skills, "README.md"), "not a skill")

	dir, err := Materialize("repo", repo)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		path string
		want string // empty: the file must not exist
	}{
		{name: "override replaces shipped skill", path: "skills/review-pr/SKILL.md", want: "repo review"},
		{name: "override subdirectory copied", path: "skills/review-pr/extra/notes.md", want: "notes"},
		{name: "loose file ignored", path: "skills/README.md"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(dir, filepath.FromSlash(c.path))
			if c.want == "" {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("%s exists, want it absent (stat err %v)", c.path, err)
				}
				return
			}
			if got := readFile(t, p); got != c.want {
				t.Errorf("%s = %q, want %q", c.path, got, c.want)
			}
		})
	}
	t.Run("other skills shipped", func(t *testing.T) {
		want, err := factory.Plugin.ReadFile("skills/implement-bead/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(dir, "skills", "implement-bead", "SKILL.md")); got != string(want) {
			t.Error("implement-bead/SKILL.md differs from the embedded file")
		}
	})
}
