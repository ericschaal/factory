package plugin

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	factory "github.com/ericschaal/factory"
	"github.com/ericschaal/factory/internal/container"
)

// TestMaterialize: the plugin on disk holds every embedded file, including
// ones whose names start with "_" (skill-creator's scripts/__init__.py),
// with a repo's .factory/skills overlay laid over it.
func TestMaterialize(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	repo := t.TempDir()
	overlay := filepath.Join(repo, ".factory", "skills", "repo-only")
	if err := os.MkdirAll(overlay, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, "SKILL.md"), []byte("---\nname: repo-only\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, err := Materialize("r", repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		".claude-plugin/plugin.json",
		"shared/team-lead.md",
		"skills/skill-creator/SKILL.md",
		"skills/skill-creator/LICENSE.txt",
		"skills/skill-creator/scripts/__init__.py",
		"skills/repo-only/SKILL.md",
	} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// relLink is a path a skill or shared rule mentions relative to its own
// folder, such as ../../shared/team-lead.md.
var relLink = regexp.MustCompile(`\.\.?/[A-Za-z0-9_./-]+`)

// TestRelativeLinksResolve: every ./ or ../ path our skills and shared rules
// mention names a file inside the plugin, so a model on any CLI can read it.
// Vendored skills (those with an UPSTREAM.md) are left as copied.
func TestRelativeLinksResolve(t *testing.T) {
	err := fs.WalkDir(factory.Plugin, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if _, err := fs.Stat(factory.Plugin, p+"/UPSTREAM.md"); err == nil {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".md") {
			return nil
		}
		b, err := fs.ReadFile(factory.Plugin, p)
		if err != nil {
			return err
		}
		for _, link := range relLink.FindAllString(string(b), -1) {
			link = strings.TrimRight(link, ".")
			target := filepath.ToSlash(filepath.Join(filepath.Dir(p), link))
			if strings.HasPrefix(target, "../") {
				t.Errorf("%s: %s leaves the plugin", p, link)
				continue
			}
			if _, err := fs.Stat(factory.Plugin, target); err != nil {
				t.Errorf("%s: %s: %v", p, link, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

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
		want, err := fs.ReadFile(factory.Plugin, p)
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
		want, err := fs.ReadFile(factory.Plugin, "skills/implement-bead/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(dir, "skills", "implement-bead", "SKILL.md")); got != string(want) {
			t.Error("implement-bead/SKILL.md differs from the embedded file")
		}
	})
}

// The live plan session's plugin directory is the image's, built from the
// materialized plugin (container/Dockerfile copies it to
// container.PluginDir): it holds the shared files plan-beads points to.
func TestMaterializedPluginHoldsSharedFiles(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	dir, err := Materialize("app-plan", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	skill, err := os.ReadFile(filepath.Join(dir, "skills", "plan-beads", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	refs := regexp.MustCompile(`\.\./\.\./shared/[a-z-]+\.md`).FindAllString(string(skill), -1)
	if len(refs) == 0 {
		t.Fatal("plan-beads points to no shared file")
	}
	for _, ref := range refs {
		if _, err := os.Stat(filepath.Join(dir, "skills", "plan-beads", ref)); err != nil {
			t.Errorf("plan-beads points to %s, which the plugin lacks: %v", ref, err)
		}
	}
	if !bytes.Contains(factory.Dockerfile, []byte("COPY plugin "+container.PluginDir)) {
		t.Errorf("the image's Dockerfile does not put the plugin at %s", container.PluginDir)
	}
}
