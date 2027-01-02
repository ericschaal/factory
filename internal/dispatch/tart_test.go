package dispatch

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
)

func TestTartImageUsesApprovedTemplateFromDefaultBranch(t *testing.T) {
	ctx := t.Context()
	r, head := recipeRepo(t, map[string]string{config.WorkspacePath: mobileRecipe})
	r.SetFacts(Facts{Branch: "main"})
	if err := r.Git.UpdateRef(ctx, "refs/remotes/origin/main", head); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.Git.Dir, config.WorkspacePath), `[docker]
image="ubuntu"`)
	if _, err := r.TartImage(ctx, nil); err == nil {
		t.Fatal("unapproved image fell back to Docker")
	}
	got, err := r.TartImage(ctx, map[string]string{"xcode-26.6": "approved"})
	if err != nil || got != "approved" {
		t.Fatalf("default branch selected %q: %v", got, err)
	}
}

func TestE2EUnapprovedTartImageHoldsRecoveryAndNewRuns(t *testing.T) {
	h := newHarness(t, 2, false)
	setRecipe := func(body string) {
		writeFile(t, filepath.Join(h.repo, config.WorkspacePath), body)
		run(t, h.repo, "git", "add", config.WorkspacePath)
		run(t, h.repo, "git", "commit", "-qm", "workspace")
		run(t, h.repo, "git", "push", "-q", "origin", "main")
	}
	setRecipe(mobileRecipe)
	const lost = "factory-20261201T000000Z-dead00"
	first := h.bead("Interrupted", "a.txt", "a\n")
	if err := h.bd.Claim(h.ctx, first, lost); err != nil {
		t.Fatal(err)
	}
	writeFile(t, jobPath(h.r, lost), `{"model":"claude:opus","implement":{}}`)
	second := h.bead("Ready", "b.txt", "b\n")
	h.tick()
	if h.show(first).Assignee != lost || len(h.starts(second, "implement-bead new")) != 0 ||
		!strings.Contains(h.out.String(), "no approved local template") {
		t.Fatalf("unapproved VM should hold both beads: %s", h.out.String())
	}
	setRecipe("")
	h.until("both jobs start on Docker after the recipe is corrected", 4, func() bool {
		return len(h.starts(first, "implement-bead new")) > 0 && len(h.starts(second, "implement-bead new")) > 0
	})
}

func TestWorkspaceSwitchKeepsEarlierWork(t *testing.T) {
	ctx := t.Context()
	r := &Repo{Name: "app", tartImage: "mac"}
	w := newFakeWorkspace(t.TempDir())
	d := &Dispatcher{Workspace: w, Tart: &TartWorkspace{}}
	id := beadWS(r, "b-1")
	if err := w.Make(ctx, id); err != nil {
		t.Fatal(err)
	}
	_, _, err := d.readyWorkspace(ctx, r, "b-1", "bead/b-1", "main", "base")
	if err == nil || !strings.Contains(err.Error(), "previous runtime") {
		t.Fatalf("switching away from an existing workspace: %v", err)
	}
	if ok, err := w.Exists(ctx, id); err != nil || !ok {
		t.Fatalf("lost previous workspace: %v", err)
	}
}

func TestTartReuseAndPrune(t *testing.T) {
	ctx := t.Context()
	r, head := recipeRepo(t, map[string]string{
		config.WorkspacePath: mobileRecipe, "build.sh": "true", "go.sum": "dependencies",
	})
	dir := t.TempDir()
	w := NewTartWorkspace(config.Tart{Images: map[string]string{"xcode-26.6": "mac"}}, &DockerWorkspace{Home: dir})
	p, err := r.preparation(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("factory-cache-%x-", sha256.Sum256([]byte(w.prefix+r.Name)))
	image := prefix + p.key("darwin-arm64", "mac@base")
	old, running := prefix+strings.Repeat("a", 64), prefix+strings.Repeat("b", 64)
	stale := w.prefix + "build." + strings.TrimPrefix(image, "factory-cache-")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
case "$1" in
  list) echo '[{"Name":"mac"},{"Name":"%s"},{"Name":"%s"},{"Name":"%s","Running":true},{"Name":"%s"}]' ;;
  get) echo '{"MACAddress":"base"}' ;;
  clone|delete) echo "$*" >>"$HOME/log" ;;
  *) exit 2 ;;
esac
`, image, old, running, stale)
	if err := os.WriteFile(filepath.Join(dir, "tart"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	name := w.prefix + "app.bead.b-1"
	got, err := w.imageAt(ctx, r, head, name)
	if err != nil || got != image {
		t.Fatalf("got %q, want cached %q: %v", got, image, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil || string(b) != "delete "+stale+"\ndelete "+old+"\nclone "+image+" "+name+"\n" {
		t.Fatalf("unexpected VM operations %q: %v", b, err)
	}
}

// TestTartSimulatorWorkspace exercises the real guest without a model sign-in.
func TestTartSimulatorWorkspace(t *testing.T) {
	image := os.Getenv("FACTORY_SMOKE_TART_IMAGE")
	if image == "" {
		t.Skip("set FACTORY_SMOKE_TART_IMAGE to a signed-out local Xcode template")
	}
	for _, bin := range []string{"docker", "tart", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := container.PinContext(ctx, container.Docker{})
	check(err)
	if !container.Doctor(ctx, container.Docker{}, runtime.GOOS, os.Stderr) {
		t.Fatal("unsafe workspace network")
	}
	r, head := recipeRepo(t, map[string]string{config.WorkspacePath: `tart.image = "ios"`})
	r.SetFacts(Facts{Branch: "main"})
	r.Mirror = filepath.Join(t.TempDir(), "mirror")
	check(r.Git.UpdateRef(ctx, "refs/remotes/origin/main", head))
	check(r.syncMirror(ctx))
	settings := config.Tart{Images: map[string]string{"ios": image}, Cap: 1, CPUs: 4, Memory: "8g"}
	r.tartImage, err = r.TartImage(ctx, settings.Images)
	check(err)
	w := NewTartWorkspace(settings, &DockerWorkspace{Home: t.TempDir()})
	id := beadWS(r, "test")
	defer func() { check(w.Remove(context.Background(), id)) }()
	fresh, err := w.Clone(ctx, r, id, "bead/test", "main")
	check(err)
	if !fresh {
		t.Fatal("expected a fresh disk")
	}
	const launch = `set -eu
device=$(xcrun simctl list -j devices available | jq -er '[.devices[][] | select(.name | startswith("iPhone"))][0].udid // empty')
xcrun simctl bootstatus "$device" -b
xcrun simctl launch "$device" com.apple.Preferences
tries=30
until axe describe-ui --udid "$device" | jq -e 'length > 0' >/dev/null; do
  tries=$((tries - 1))
  [ "$tries" -gt 0 ] || { echo "Settings did not expose a UI" >&2; exit 1; }
  sleep 2
done
xcrun simctl io "$device" screenshot /work/simulator.png
xcrun simctl shutdown "$device"`
	check(w.active[id].Exec(ctx, nil, io.Discard, container.MaxOutput, "sh", "-c", launch))
	check(w.stop(id))
	fresh, err = w.Clone(ctx, r, id, "bead/test", "main")
	check(err)
	if fresh {
		t.Fatal("lost the bead's disk on restart")
	}
	_, err = w.active[id].Output(ctx, "test", "-s", "/work/simulator.png")
	check(err)
}
