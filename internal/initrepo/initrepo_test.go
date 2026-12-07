package initrepo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/github"
)

// TestDetectLive reads a real repo's branch rules (GETs only). Run with
// FACTORY_LIVE_REPO=/path/to/checkout.
func TestDetectLive(t *testing.T) {
	repo := os.Getenv("FACTORY_LIVE_REPO")
	if repo == "" {
		t.Skip("FACTORY_LIVE_REPO not set")
	}
	d, err := Detect(context.Background(), repo, &github.Client{Dir: repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", d)
}

func TestWriteConfigKeepsEdits(t *testing.T) {
	dir := t.TempDir()
	d := &Detected{DefaultBranch: "main", MergeMethods: []string{"merge"}, Test: "make test"}
	if err := writeConfig(dir, d); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, ".factory", "config.toml")
	b, _ := os.ReadFile(p)
	edited := strings.Replace(string(b), `test = "make test"`, `test = "cargo xtask check"`, 1)
	if err := os.WriteFile(p, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	d.MergeMethods = []string{"squash", "merge"}
	if err := writeConfig(dir, d); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(p)
	s := string(b)
	if !strings.Contains(s, `test = "cargo xtask check"`) || !strings.Contains(s, `merge_methods = ["squash", "merge"]`) {
		t.Fatalf("got:\n%s", s)
	}
}

// What factory init writes is a config the dispatcher loads.
func TestWrittenConfigLoads(t *testing.T) {
	dir := t.TempDir()
	if err := writeConfig(dir, &Detected{DefaultBranch: "main", MergeMethods: []string{"merge"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadRepo(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(config.RepoConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "backend") {
		t.Errorf("the written config sets models.backend:\n%s", b)
	}
}

func TestIgnoreIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("target/"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := ignore(dir, ".factory/events.jsonl", ".factory/runs/"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if strings.Count(string(b), ".factory/runs/") != 1 || !strings.HasPrefix(string(b), "target/\n") {
		t.Fatalf("got %q", b)
	}
}
