package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReviewModels(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       ModelList
	}{
		{"one model", "[models]\nreview = \"opus\"\n", ModelList{"opus"}},
		{"a list of models", "[models]\nreview = [\"opus\", \"fable\"]\n", ModelList{"opus", "fable"}},
		{"no models section", "[repo]\ndefault_branch = \"main\"\n", ModelList{"opus"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			os.MkdirAll(filepath.Join(dir, ".factory"), 0o755)
			os.WriteFile(RepoConfigPath(dir), []byte(c.body), 0o644)
			r, err := LoadRepo(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.Models.Review, c.want) {
				t.Errorf("%q: got %v, want %v", c.body, r.Models.Review, c.want)
			}
			if r.Models.Implement != "opus" {
				t.Errorf("default implement model lost: %+v", r.Models)
			}
		})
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
