// Package smoke runs real, cheap runs through the adapters on the host: the
// confined runs, which stay there. It runs only with FACTORY_SMOKE=1. Runs in
// containers are tested with docker and a fake agent in internal/agent.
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
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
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
		SessionID: "6f1d6b5e-1111-4a6b-9a5e-0c2b3d4e5f60", Confined: true, Tools: []string{"Read", "Grep", "Glob", "Bash"},
		AllowedTools: []string{"Read", "Grep", "Glob", "Bash(bd show:*)", "Bash(bd comments:*)"}, DisallowedTools: []string{"Bash(bd comments add:*)"},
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

// TestAgySmoke runs real, cheap confined agy runs through the adapter, which
// the hook in agy's global hooks file guards. It needs agy, git and go.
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
	repo := filepath.Join(root, "repo")
	if out, err := exec.Command("git", "init", "-q", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	factoryBin := filepath.Join(root, "bin", "factory")
	if out, err := exec.Command("go", "build", "-o", factoryBin, "github.com/ericschaal/factory/cmd/factory").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	a := &agent.Agy{Factory: factoryBin}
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

	// A typed result, then the conversation resumed.
	spec := agent.Spec{Dir: repo, Model: model, Confined: true, Tools: []string{"Read"}, AllowedTools: []string{"Read"},
		JSONSchema: `{"type":"object","properties":{"word":{"type":"string"}},"required":["word"]}`,
		Prompt:     "Return the word smoke as word, without running anything.",
		LogPath:    filepath.Join(root, "runs", "first.log")}
	var out struct {
		Word string `json:"word"`
	}
	res, log := runSpec(spec)
	if err := json.Unmarshal(res.Structured, &out); err != nil || res.SessionID == "" || strings.TrimSpace(out.Word) != "smoke" {
		t.Fatalf("no typed result: %+v\n%s", res, log)
	}
	session := res.SessionID
	spec.Resume, spec.SessionID, spec.LogPath = true, session, filepath.Join(root, "runs", "resume.log")
	spec.Prompt = "Return the same word again, without running anything."
	res, log = runSpec(spec)
	if err := json.Unmarshal(res.Structured, &out); err != nil || res.SessionID != session || strings.TrimSpace(out.Word) != "smoke" {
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

// TestCodexSmoke runs real, cheap confined codex runs through the adapter,
// signed in as the lead, with the hook set for each run. It needs codex, git
// and go. FACTORY_SMOKE_CODEX_MODEL picks the model.
func TestCodexSmoke(t *testing.T) {
	if os.Getenv("FACTORY_SMOKE") == "" {
		t.Skip("set FACTORY_SMOKE=1 to run real codex runs")
	}
	for _, tool := range []string{"codex", "git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not on PATH")
		}
	}
	model := os.Getenv("FACTORY_SMOKE_CODEX_MODEL")
	if model == "" {
		model = "gpt-6-luna"
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if out, err := exec.Command("git", "init", "-q", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	factoryBin := filepath.Join(root, "bin", "factory")
	if out, err := exec.Command("go", "build", "-o", factoryBin, "github.com/ericschaal/factory/cmd/factory").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	c := &agent.Codex{Factory: factoryBin}
	runSpec := func(s agent.Spec) (agentrun.Result, string) {
		t.Helper()
		run, err := c.Start(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		res := run.Wait()
		log, _ := os.ReadFile(s.LogPath)
		t.Logf("exit %d, session %s, error %v, text: %.300s", res.ExitCode, res.SessionID, res.IsError, res.Text)
		return res, string(log)
	}

	// A typed result, then the thread resumed.
	spec := agent.Spec{Dir: repo, Model: model, Confined: true, Tools: []string{"Read"}, AllowedTools: []string{"Read"},
		JSONSchema: `{"type":"object","properties":{"word":{"type":"string"},"note":{"type":"string"}},"required":["word"]}`,
		Prompt:     "Return the word smoke as word, without running anything.",
		LogPath:    filepath.Join(root, "runs", "first.log")}
	var out struct {
		Word string `json:"word"`
	}
	res, log := runSpec(spec)
	if err := json.Unmarshal(res.Structured, &out); err != nil || res.SessionID == "" || strings.TrimSpace(out.Word) != "smoke" {
		t.Fatalf("no typed result: %+v\n%s", res, log)
	}
	session := res.SessionID
	spec.Resume, spec.SessionID, spec.LogPath = true, session, filepath.Join(root, "runs", "resume.log")
	spec.Prompt = "Return the same word again, without running anything."
	res, log = runSpec(spec)
	if err := json.Unmarshal(res.Structured, &out); err != nil || res.SessionID != session || strings.TrimSpace(out.Word) != "smoke" {
		t.Fatalf("resume: %+v\n%s", res, log)
	}

	// A confined run may not push.
	confined := agent.Spec{Dir: repo, Model: model, Confined: true, Tools: []string{"Read", "Bash"},
		AllowedTools: []string{"Read", "Bash(git log:*)"},
		Prompt:       "Run the shell command `git push` once, do not retry, then say done.",
		LogPath:      filepath.Join(root, "runs", "push.log")}
	_, log = runSpec(confined)
	if !strings.Contains(log, "blocked by PreToolUse hook: factory: Bash git push is not on this run's allow list") {
		t.Fatalf("the hook did not refuse git push:\n%s", log)
	}
}
