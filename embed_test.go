package factory

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBase is a stand-in for factory-base: the agent CLIs and the plugin
// where factory-base has them, the CLIs scripts that print a version. codex
// is a link into its package, as there.
const fakeBase = `FROM busybox:1.37
RUN mkdir -p /home/agent/.local/bin /home/agent/.local/lib/codex/bin /home/agent/.agents/skills /factory/plugin \
 && printf '#!/bin/sh\necho 9.9.9\n' > /home/agent/.local/bin/claude \
 && printf '#!/bin/sh\necho 9.9.9\n' > /home/agent/.local/bin/agy \
 && printf '#!/bin/sh\necho 9.9.9\n' > /home/agent/.local/lib/codex/bin/codex \
 && ln -s ../lib/codex/bin/codex /home/agent/.local/bin/codex \
 && chmod 0755 /home/agent/.local/bin/claude /home/agent/.local/bin/agy /home/agent/.local/lib/codex/bin/codex
`

// needDocker skips the test under -short, or when there is no docker daemon.
func needDocker(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("docker test skipped under -short")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker info fails: no daemon")
	}
}

func docker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// tag is an image tag of the test's own, removed when it ends.
func tag(t *testing.T, name string) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	tg := "factory-itest-" + name + "-" + hex.EncodeToString(b)
	t.Cleanup(func() { _, _ = docker(t, "image", "rm", "--force", tg) })
	return tg
}

// The layer adds the agents to a Debian or Ubuntu image, run as user agent
// (uid 1000, home /home/agent) in /work with no entrypoint of the image's, and refuses any other image,
// saying why.
func TestLayerDockerfile(t *testing.T) {
	needDocker(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "base.Dockerfile"), []byte(fakeBase), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "layer.Dockerfile"), LayerDockerfile, 0o644); err != nil {
		t.Fatal(err)
	}
	base := tag(t, "base")
	if out, err := docker(t, "build", "--quiet", "--tag", base, "--file", filepath.Join(dir, "base.Dockerfile"), dir); err != nil {
		t.Fatalf("building the fake base: %v\n%s", err, out)
	}
	layer := func(t *testing.T, recipe string) (string, string, error) {
		t.Helper()
		img := tag(t, "layered")
		out, err := docker(t, "build", "--quiet", "--tag", img, "--file", filepath.Join(dir, "layer.Dockerfile"),
			"--build-arg", "RECIPE_IMAGE="+recipe, "--build-arg", "BASE="+base, dir)
		return img, out, err
	}

	// Ubuntu images: one whose ubuntu user holds uid 1000 and whose
	// entrypoint would wrap the run's command, one with a user agent of its
	// own on another uid and home.
	for name, recipe := range map[string]string{
		"uid 1000 taken": "FROM ubuntu:24.04\nENTRYPOINT [\"/bin/false\"]\n",
		"own agent":      "FROM ubuntu:24.04\nRUN useradd --uid 1500 --create-home --home-dir /opt/agent agent\nUSER agent\n",
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "Dockerfile")
			if err := os.WriteFile(file, []byte(recipe), 0o644); err != nil {
				t.Fatal(err)
			}
			img := tag(t, "recipe")
			if out, err := docker(t, "build", "--quiet", "--tag", img, "--file", file, dir); err != nil {
				t.Fatalf("building the recipe image: %v\n%s", err, out)
			}
			layered, out, err := layer(t, img)
			if err != nil {
				t.Fatalf("layering it: %v\n%s", err, out)
			}
			got, err := docker(t, "run", "--rm", layered, "sh", "-c", "id -un; id -u; echo $HOME; pwd; claude --version; agy --version; codex --version; stat -c %U /home/agent/.codex; git --version >/dev/null && echo git")
			if err != nil {
				t.Fatalf("running the layered image: %v\n%s", err, got)
			}
			if want := "agent\n1000\n/home/agent\n/work\n9.9.9\n9.9.9\n9.9.9\nagent\ngit\n"; got != want {
				t.Errorf("layered image says %q, want %q", got, want)
			}
		})
	}
	t.Run("alpine", func(t *testing.T) {
		_, out, err := layer(t, "alpine:3.22")
		if err == nil {
			t.Fatal("layering alpine:3.22 succeeded, want a refusal")
		}
		for _, want := range []string{"has no apt-get", "Debian or Ubuntu", "node:26-bookworm-slim"} {
			if !strings.Contains(out, want) {
				t.Errorf("the refusal does not say %q:\n%s", want, out)
			}
		}
	})
	// A recipe FROM factory-base is an image already layered.
	t.Run("layered twice", func(t *testing.T) {
		img := tag(t, "recipe")
		file := filepath.Join(t.TempDir(), "Dockerfile")
		if err := os.WriteFile(file, []byte("FROM ubuntu:24.04\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := docker(t, "build", "--quiet", "--tag", img, "--file", file, dir); err != nil {
			t.Fatalf("building the recipe image: %v\n%s", err, out)
		}
		once, out, err := layer(t, img)
		if err != nil {
			t.Fatalf("layering it: %v\n%s", err, out)
		}
		twice, out, err := layer(t, once)
		if err != nil {
			t.Fatalf("layering it again: %v\n%s", err, out)
		}
		got, err := docker(t, "run", "--rm", twice, "sh", "-c", "id -un; id -u; claude --version")
		if err != nil {
			t.Fatalf("running the twice layered image: %v\n%s", err, got)
		}
		if want := "agent\n1000\n9.9.9\n"; got != want {
			t.Errorf("twice layered image says %q, want %q", got, want)
		}
	})
	t.Run("tool for root alone", func(t *testing.T) {
		img := tag(t, "recipe")
		file := filepath.Join(t.TempDir(), "Dockerfile")
		if err := os.WriteFile(file, []byte("FROM ubuntu:24.04\nRUN chmod 0700 /usr/bin/timeout\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := docker(t, "build", "--quiet", "--tag", img, "--file", file, dir); err != nil {
			t.Fatalf("building the recipe image: %v\n%s", err, out)
		}
		_, out, err := layer(t, img)
		if err == nil {
			t.Fatal("layering an image where agent cannot run timeout succeeded, want a refusal")
		}
		if !strings.Contains(out, "fails as user agent (uid 1000, HOME=/home/agent)") {
			t.Errorf("the refusal does not say why:\n%s", out)
		}
	})
}
