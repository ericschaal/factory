// Package smoke runs one real, cheap claude run through the adapter with the
// embedded plugin. It needs claude and bd, and runs only with FACTORY_SMOKE=1.
package smoke

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/plugin"
)

func TestClaudeSmoke(t *testing.T) {
	if os.Getenv("FACTORY_SMOKE") == "" {
		t.Skip("set FACTORY_SMOKE=1 to run a real claude run")
	}
	root := t.TempDir()
	t.Setenv("FACTORY_HOME", filepath.Join(root, "home"))
	repo := filepath.Join(root, "repo")
	sh := func(dir string, args ...string) string {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	os.MkdirAll(repo, 0o755)
	sh(repo, "git", "init", "-q", "-b", "main")
	sh(repo, "git", "commit", "-q", "--allow-empty", "-m", "init")
	sh(repo, "bd", "init", "--prefix", "s", "--quiet")
	id := sh(repo, "bd", "create", "--title", "smoke", "--labels", "stage:implement", "--silent")
	before := sh(repo, "bd", "comments", id, "--json")

	dir, err := plugin.Materialize("smoke", repo)
	if err != nil {
		t.Fatal(err)
	}
	c := &agent.Claude{}
	spec := agent.Spec{Dir: repo, Model: "haiku", Skill: "review-pr", Prompt: id,
		SessionID: "6f1d6b5e-1111-4a6b-9a5e-0c2b3d4e5f60", AllowedTools: []string{"Read", "Grep", "Glob", "Bash"},
		PluginDir: dir, Env: []string{"FACTORY_RUN_ID=factory-smoke", "FACTORY_MODEL=haiku", "FACTORY_SESSION_ID=6f1d6b5e-1111-4a6b-9a5e-0c2b3d4e5f60"},
		LogPath: filepath.Join(root, "run.log"), PIDPath: filepath.Join(root, "run.pid")}
	run, err := c.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	t.Logf("exit %d, session %s, error %v, text: %.300s", res.ExitCode, res.SessionID, res.IsError, res.Text)
	if res.SessionID != spec.SessionID || res.Text == "" {
		t.Fatalf("result line not parsed: %+v", res)
	}
	if after := sh(repo, "bd", "comments", id, "--json"); after != before {
		t.Fatalf("review-pr wrote to a bead that is not at stage:review:\n%s", after)
	}
	if _, err := os.Stat(spec.PIDPath); !os.IsNotExist(err) {
		t.Fatal("pid file left behind")
	}

	// Kill stops a run promptly.
	spec.SessionID = "6f1d6b5e-2222-4a6b-9a5e-0c2b3d4e5f60"
	spec.Skill, spec.Prompt = "", "Count slowly from 1 to 500, one number per line."
	spec.LogPath = filepath.Join(root, "kill.log")
	run, err = c.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	start := time.Now()
	run.Kill()
	if res := run.Wait(); !res.Killed || time.Since(start) > 15*time.Second {
		t.Fatalf("kill: %+v after %s", res, time.Since(start))
	}
}
