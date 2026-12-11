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
	path := filepath.Join(dir, ".gitignore")
	if err := os.WriteFile(path, []byte("target/\n.factory/events.jsonl"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := ignoreRuntimeFiles(dir); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), "\n.factory/events.jsonl.lock\n") != 1 ||
		strings.Count(string(b), "\n.factory/events.jsonl\n") != 1 ||
		!strings.HasPrefix(string(b), "target/\n") {
		t.Fatalf("got %q", b)
	}
}
