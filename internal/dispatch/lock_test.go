package dispatch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunningProbesTheLock(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	if Running() {
		t.Fatal("running with no lock file")
	}
	f, err := Lock()
	if err != nil {
		t.Fatal(err)
	}
	if !Running() {
		t.Error("not running while the lock is held")
	}
	pid, _ := os.ReadFile(filepath.Join(os.Getenv("FACTORY_HOME"), "dispatcher.lock"))
	f.Close()
	if Running() {
		t.Error("running after the lock was released")
	}
	if after, _ := os.ReadFile(filepath.Join(os.Getenv("FACTORY_HOME"), "dispatcher.lock")); string(after) != string(pid) {
		t.Errorf("the probe changed the lock file: %q, was %q", after, pid)
	}
}
