package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReviewModels(t *testing.T) {
	for body, want := range map[string]ModelList{
		"[models]\nreview = \"opus\"\n":              {"opus"},
		"[models]\nreview = [\"opus\", \"fable\"]\n": {"opus", "fable"},
		"[repo]\ndefault_branch = \"main\"\n":        {"opus", "fable"},
	} {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, ".factory"), 0o755)
		os.WriteFile(RepoConfigPath(dir), []byte(body), 0o644)
		r, err := LoadRepo(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(r.Models.Review, want) {
			t.Errorf("%q: got %v, want %v", body, r.Models.Review, want)
		}
		if r.Models.Implement != "sonnet" {
			t.Errorf("default implement model lost: %+v", r.Models)
		}
	}
}

func TestExampleConfigLoads(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".factory"), 0o755)
	b, err := os.ReadFile("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(RepoConfigPath(dir), b, 0o644)
	if _, err := LoadRepo(dir); err != nil {
		t.Fatal(err)
	}
}
