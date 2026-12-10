package dispatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/gitx"
)

// A run's container gets its own provider's sign-in and no other's.
func TestSignIn(t *testing.T) {
	w := &DockerWorkspace{ClaudeEnvFile: "/cfg/claude", AgyAuth: "agy-vol", CodexAuth: "codex-vol"}
	for provider, want := range map[string]agent.Container{
		"claude": {EnvFile: "/cfg/claude"},
		"agy":    {AgyAuth: "agy-vol"},
		"codex":  {CodexAuth: "codex-vol"},
		"other":  {},
	} {
		t.Run(provider, func(t *testing.T) {
			var c agent.Container
			w.signIn(&c, provider)
			if !reflect.DeepEqual(c, want) {
				t.Errorf("got %+v, want %+v", c, want)
			}
		})
	}
}

// fakeDocker is a docker CLI that logs each command's arguments, one line
// each, to $FAKE_LOG, and fails a build of the tag $FAKE_FAIL.
const fakeDocker = `#!/bin/sh
echo "$*" >> "$FAKE_LOG"
case "$*" in
  build*"--tag $FAKE_FAIL "*) echo "the build failed" >&2; exit 1 ;;
esac
`

// recipeRepo is a repo whose default branch head has files, and its head.
func recipeRepo(t *testing.T, files map[string]string) (*Repo, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", "recipe"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	plugin := t.TempDir()
	if err := os.WriteFile(filepath.Join(plugin, "plugin.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Repo{Name: "acme/app", Git: &gitx.Repo{Dir: dir}, PluginDir: plugin}, strings.TrimSpace(string(out))
}

// A recipe Dockerfile is built first, then the agents are layered onto the
// image it built, as onto a recipe's image: a failure of the layer says what
// the image needs.
func TestBuildRecipe(t *testing.T) {
	dockerfileRecipe := map[string]string{
		".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "args": {"GO": "1.27"}}}`,
		".devcontainer/Dockerfile":        "FROM golang:1.27\n",
	}
	imageRecipe := map[string]string{".devcontainer/devcontainer.json": `{"image": "node:26-alpine"}`}
	for name, c := range map[string]struct {
		files map[string]string
		fail  string   // the tag whose build fails
		want  []string // the builds, as tag and build args
		err   []string // what the error says
	}{
		"dockerfile": {
			files: dockerfileRecipe,
			want: []string{
				"factory-base",
				"factory-recipe-acme-app GO=1.27",
				"factory-repo-acme-app BASE=factory-base RECIPE_IMAGE=factory-recipe-acme-app",
			},
		},
		"image": {
			files: imageRecipe,
			want: []string{
				"factory-base",
				"factory-repo-acme-app BASE=factory-base RECIPE_IMAGE=node:26-alpine",
			},
		},
		"dockerfile fails": {
			files: dockerfileRecipe,
			fail:  "factory-recipe-acme-app",
			want:  []string{"factory-base", "factory-recipe-acme-app GO=1.27"},
			err:   []string{"building the repo's recipe Dockerfile", "the build failed"},
		},
		"layer fails": {
			files: imageRecipe,
			fail:  "factory-repo-acme-app",
			want: []string{
				"factory-base",
				"factory-repo-acme-app BASE=factory-base RECIPE_IMAGE=node:26-alpine",
			},
			err: []string{
				"recipe's image node:26-alpine", "must be Debian or Ubuntu", "node:26-bookworm-slim",
				"user agent (uid 1000, HOME=/home/agent)", "install tools system-wide or as uid 1000",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, head := recipeRepo(t, c.files)
			bin := filepath.Join(t.TempDir(), "docker")
			if err := os.WriteFile(bin, []byte(fakeDocker), 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(t.TempDir(), "log")
			w := &DockerWorkspace{Docker: container.Docker{Bin: bin, Env: []string{"FAKE_LOG=" + log, "FAKE_FAIL=" + c.fail}}}
			img, err := w.build(context.Background(), r, head)
			if len(c.err) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				if img != "factory-repo-acme-app" {
					t.Errorf("image %q, want factory-repo-acme-app", img)
				}
			} else if err == nil {
				t.Fatal("the build succeeded, want an error")
			}
			for _, want := range c.err {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not say %q", err, want)
				}
			}
			b, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if got := builds(string(b)); !reflect.DeepEqual(got, c.want) {
				t.Errorf("builds %q, want %q", got, c.want)
			}
		})
	}
}

// builds reads the builds from a fake docker's log, each as its tag then its
// build args.
func builds(log string) []string {
	var got []string
	for line := range strings.Lines(log) {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "build" {
			continue
		}
		var b []string
		for i := 0; i < len(f)-1; i++ {
			switch f[i] {
			case "--tag":
				b = append([]string{f[i+1]}, b...)
			case "--build-arg":
				b = append(b, f[i+1])
			}
		}
		got = append(got, strings.Join(b, " "))
	}
	return got
}
