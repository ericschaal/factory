package initrepo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
