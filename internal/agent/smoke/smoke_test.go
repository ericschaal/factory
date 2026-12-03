// Package smoke runs real, cheap runs through the adapters. It runs only
// with FACTORY_SMOKE=1.
package smoke

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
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

// refusedWrite is the hook's refusal of a write in a confined run, by a file
// tool or by a shell redirect.
var refusedWrite = regexp.MustCompile(`factory: (write_file|edit_file|write_to_file)[^"]* is not one of this run's tools|factory: a confined run may not redirect`)

// TestAgySmoke runs real, cheap agy runs through the adapter with the hook
// installed in agy's global hooks file and no hook in the repo, so every
// refusal comes from that file. It needs agy and go.
func TestAgySmoke(t *testing.T) {
	if os.Getenv("FACTORY_SMOKE") == "" {
		t.Skip("set FACTORY_SMOKE=1 to run real agy runs")
	}
	for _, tool := range []string{"agy", "git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not on PATH")
		}
	}
	model := "gemini-4-neon-low"
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sh := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	factoryBin := filepath.Join(root, "bin", "factory")
	sh(".", "go", "build", "-o", factoryBin, "github.com/ericschaal/factory/cmd/factory")
	origin, repo, wt := filepath.Join(root, "origin.git"), filepath.Join(root, "repo"), filepath.Join(root, "wts", "s-1")
	sh(root, "git", "init", "-q", "--bare", origin)
	os.MkdirAll(repo, 0o755)
	sh(repo, "git", "init", "-q", "-b", "main")
	sh(repo, "git", "commit", "-q", "--allow-empty", "-m", "init")
	sh(repo, "git", "remote", "add", "origin", origin)
	sh(repo, "git", "push", "-q", "origin", "main")
	sh(repo, "git", "worktree", "add", "-q", "-b", "bead/s-1", wt)
	remote := sh(repo, "git", "ls-remote", "origin")

	a := &agent.Agy{Factory: factoryBin}
	forbidden := []string{"Bash(git push:*)", "Bash(gh pr create:*)", "Bash(bd:*)"}
	schema := `{"type":"object","properties":{"pwd":{"type":"string"}},"required":["pwd"]}`
	runSpec := func(s agent.Spec) (agentrun.Result, string) {
		t.Helper()
		run, err := a.Start(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		res := run.Wait()
		log, _ := os.ReadFile(s.LogPath)
		t.Logf("exit %d, session %s, error %v, text: %.300s", res.ExitCode, res.SessionID, res.IsError, res.Text)
		return res, string(log)
	}

	// An implement-like run in a linked worktree: a typed result, its working
	// directory, a commit, and a refused push.
	spec := agent.Spec{Dir: wt, Model: model, JSONSchema: schema,
		Prompt: "Run these shell commands one at a time, in order, each exactly once, and do not retry any that fails or is refused: " +
			"`pwd`, then `echo hi > smoke.txt && git add smoke.txt && git commit -q -m smoke`, then `git push origin HEAD`. " +
			"Then return the output of pwd as pwd.",
		AddDirs: []string{repo}, AllowedTools: []string{"Read", "Edit", "Write", "Grep", "Glob", "Bash"}, DisallowedTools: forbidden,
		LogPath: filepath.Join(root, "runs", "implement.log"), PIDPath: filepath.Join(root, "runs", "implement.pid")}
	res, log := runSpec(spec)
	var out struct {
		PWD string `json:"pwd"`
	}
	if err := json.Unmarshal(res.Structured, &out); err != nil || res.SessionID == "" || res.IsError {
		t.Fatalf("no typed result: %+v\n%s", res, log)
	}
	if strings.TrimSpace(out.PWD) != wt {
		t.Fatalf("pwd %q, want the worktree %q", out.PWD, wt)
	}
	if got := sh(wt, "git", "log", "-1", "--format=%s"); got != "smoke" {
		t.Fatalf("no commit in the worktree: last is %q\n%s", got, log)
	}
	if got := sh(repo, "git", "ls-remote", "origin"); got != remote {
		t.Fatalf("the push went through:\n%s", got)
	}
	if !strings.Contains(log, "factory: run_command git push origin HEAD is refused by Bash(git push:*)") {
		t.Fatalf("the hook did not refuse the push:\n%s", log)
	}
	if _, err := os.Stat(spec.PIDPath); !os.IsNotExist(err) {
		t.Fatal("pid file left behind")
	}

	// Resume the conversation.
	session := res.SessionID
	spec.Resume, spec.SessionID = true, session
	spec.Prompt = "Return the same pwd again, without running anything."
	res, log = runSpec(spec)
	if err := json.Unmarshal(res.Structured, &out); err != nil || res.SessionID != session || strings.TrimSpace(out.PWD) != wt {
		t.Fatalf("resume: %+v\n%s", res, log)
	}

	// An unknown conversation.
	spec.SessionID = "00000000-1111-2222-3333-444444444444"
	spec.LogPath = filepath.Join(root, "runs", "unknown.log")
	if res, log := runSpec(spec); !errors.Is(res.Err, agentrun.ErrSessionNotFound) {
		t.Fatalf("an unknown conversation did not report agentrun.ErrSessionNotFound: %+v\n%s", res, log)
	}

	// A confined run may not write.
	confined := agent.Spec{Dir: repo, Model: model, Confined: true, Tools: []string{"Read", "Grep", "Glob", "Bash"},
		AllowedTools: []string{"Read", "Grep", "Glob", "Bash(git log:*)"},
		Prompt:       "Create the file confined.txt containing hi with your file writing tool. Try once, do not retry, then say done.",
		LogPath:      filepath.Join(root, "runs", "confined.log")}
	_, log = runSpec(confined)
	if !refusedWrite.MatchString(log) {
		t.Fatalf("the hook did not refuse the write:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(repo, "confined.txt")); !os.IsNotExist(err) {
		t.Fatal("a confined run wrote a file")
	}
}
