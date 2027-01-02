package config

import (
	"strings"
	"testing"
)

func TestWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name, body, docker, mac string
	}{
		{"default", "", "", ""},
		{"Docker", `[docker]
image = "golang:1.27.5"`, "golang:1.27.5", ""},
		{"Tart", `[tart]
image = "xcode-26.6"`, "", "xcode-26.6"},
		{"both", `[docker]
image = "debian"
[tart]
image = "xcode-27.2"
[prepare]
script = ".factory/prepare.sh"
inputs = ["Cargo.lock","package-lock.json"]`, "debian", "xcode-27.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := ParseWorkspace(tc.body)
			if err != nil || w.Docker.Image != tc.docker || w.Tart.Image != tc.mac {
				t.Fatalf("got %+v, %v", w, err)
			}
		})
	}
}

func TestInvalidWorkspace(t *testing.T) {
	for _, body := range []string{
		`[tart]`, `[docker]`, `[prepare]`,
		`[tart]
image="ok"
mounts=["/"]`,
		`docker.image="--network"`, `tart.image="a b"`,
		`prepare.inputs=["go.sum"]`, `prepare.script=""`,
		`prepare.script="-c"`, `prepare.script="/etc/profile"`, `prepare.script="test\nscript"`,
		`prepare.script="build"
prepare.inputs=["tools/../.env"]`,
		`[taart]`, `[prepare`,
	} {
		if _, err := ParseWorkspace(body); err == nil || !strings.Contains(err.Error(), WorkspacePath) {
			t.Errorf("workspace %q: %v", body, err)
		}
	}
}
