package plugin

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	factory "github.com/ericschaal/factory"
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
		b, err := factory.Plugin.ReadFile(p)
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
