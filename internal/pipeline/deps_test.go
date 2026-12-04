package pipeline

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNoProcessDeps keeps pipeline's decisions pure: no package it links may
// start a process, so a decision cannot call bd, gh, git or an agent.
func TestNoProcessDeps(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not on PATH")
	}
	out, err := exec.Command(gobin, "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		switch dep {
		case "os/exec", "github.com/ericschaal/factory/internal/sh":
			t.Errorf("internal/pipeline depends on %s; move what it needs into a package that starts no processes", dep)
		}
	}
}
