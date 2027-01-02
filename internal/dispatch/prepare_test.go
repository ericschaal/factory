package dispatch

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
)

const mobileRecipe = `[docker]
image = "debian"
[tart]
image = "xcode-26.6"
[prepare]
script = "build.sh"
`

func TestPreparedInputs(t *testing.T) {
	ctx := t.Context()
	r, head := recipeRepo(t, map[string]string{
		config.WorkspacePath: mobileRecipe, "mise.toml": "[tools]", "mise.lock": "v1",
		"build.sh": "go mod download", "go.sum": "dependencies", "app.go": "package app",
		"mobile/ios/Podfile.lock": "pods", "assets/new-icon.png": "icon",
	})
	writeFile(t, filepath.Join(r.Git.Dir, "build.sh"), "uncommitted")
	p, err := r.preparation(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(p.ids)); !slices.Equal(got, []string{"build.sh", "go.sum", "mise.lock", "mise.toml", "mobile/ios/Podfile.lock"}) {
		t.Fatalf("unexpected cache keys: %v", got)
	}
	writeFile(t, filepath.Join(r.Git.Dir, ".env"), "private")
	files := setupArchive(t, r, p)
	if files["build.sh"] != "go mod download" || files["assets/new-icon.png"] != "icon" || files["app.go"] != "package app" {
		t.Fatalf("setup did not get the committed project: %v", files)
	}
	if _, found := files[".env"]; found {
		t.Fatal("untracked file in the build")
	}
	key := p.key("mac")
	if key == p.key("linux") {
		t.Fatal("base did not affect the cache")
	}
	for path, body := range p.ids {
		p.ids[path] = body + "changed"
		if key == p.key("mac") {
			t.Errorf("%s did not invalidate", path)
		}
		p.ids[path] = body
	}
	if key != p.key("mac") {
		t.Error("unstable key")
	}
}

func setupArchive(t *testing.T, r *Repo, p preparation) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "project.tar")
	if err := p.archive(t.Context(), r, file); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	tr := tar.NewReader(in)
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			files[h.Name] = string(b)
		}
	}
}

func TestMiseAloneNeedsNoSource(t *testing.T) {
	r, head := recipeRepo(t, map[string]string{".mise.toml": "[tools]", "mise.lock": "v1", "yarn.lock": "sample", "app.go": "package app"})
	p, err := r.preparation(t.Context(), head)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{".mise.toml": "[tools]", "mise.lock": "v1"}
	if got := setupArchive(t, r, p); !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMissingPreparationInputs(t *testing.T) {
	for _, tc := range []struct {
		files   map[string]string
		missing string
	}{
		{map[string]string{"mise.lock": "v1"}, "mise.toml"},
		{map[string]string{config.WorkspacePath: mobileRecipe, "go.sum": "ok"}, "build.sh"},
		{map[string]string{config.WorkspacePath: mobileRecipe + `inputs=["custom.txt"]`, "build.sh": "true"}, "custom.txt"},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			r, head := recipeRepo(t, tc.files)
			if _, err := r.preparation(t.Context(), head); err == nil || !strings.Contains(err.Error(), tc.missing) {
				t.Fatalf("expected missing %s, got %v", tc.missing, err)
			}
		})
	}
}

func TestDockerReuseAcrossCommits(t *testing.T) {
	r, first := recipeRepo(t, map[string]string{config.WorkspacePath: `prepare.script = "build.sh"`, "build.sh": "true", "mise.toml": "[tools]", "mise.lock": "old"})
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	const script = `#!/bin/sh
set -eu
case "$1" in
  version) echo linux/arm64 ;;
  image) if [ -f "$STATE/key" ]; then printf 'sha256:%064d %s\n' 2 "$(cat "$STATE/key")"; else echo 'no such image' >&2; exit 1; fi ;;
  build)
    echo build >>"$STATE/log"
    for arg; do case "$arg" in KEY=*) echo "${arg#KEY=}" > "$STATE/key";; esac; done
    printf 'sha256:%064d\n' 2 ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FACTORY_HOME", dir)
	check := func(head string, builds int) {
		t.Helper()
		w := &DockerWorkspace{Home: dir, Docker: container.Docker{Bin: bin, Env: []string{"STATE=" + dir}}}
		got, err := w.ImageAt(t.Context(), r, head)
		if err != nil || got != fmt.Sprintf("sha256:%064d", 2) {
			t.Fatalf("got %q: %v", got, err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "log"))
		if err != nil || strings.Count(string(b), "build") != builds {
			t.Fatalf("builds %q want %d: %v", b, builds, err)
		}
	}
	commit := func(path string) string {
		writeFile(t, filepath.Join(r.Git.Dir, path), "new")
		run(t, r.Git.Dir, "git", "add", path)
		run(t, r.Git.Dir, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "change "+path)
		return run(t, r.Git.Dir, "git", "rev-parse", "HEAD")
	}
	check(first, 2)
	check(commit("app.go"), 2)
	check(commit("icon.png"), 2)
	check(commit("mise.lock"), 4)
	check(commit("package-lock.json"), 6)
	check(commit("build.sh"), 8)
}
