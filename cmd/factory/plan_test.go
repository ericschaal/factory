package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/events"
)

func TestPlanPromptAlwaysStartsTheSkill(t *testing.T) {
	if got := planPrompt(""); got != "" {
		t.Errorf("no goal: %q", got)
	}
	if got := planPrompt("clean the tests"); got != "plan clean the tests" {
		t.Errorf("goal: %q", got)
	}
}

func TestInteractiveBackends(t *testing.T) {
	for name, backend := range agent.Backends() {
		if _, ok := backend.(interactiveBackend); ok != (name == "claude") {
			t.Errorf("%s interactive support = %v", name, ok)
		}
	}
}

// factory plan starts the interactive session of models.plan's first model
// that no limit stops and whose provider has one, with the provider's own
// model id, and says in one line when there is none.
func TestOwnerCommand(t *testing.T) {
	backends := map[string]agent.Backend{"claude": &agent.Claude{Bin: "/bin/sh"}, "agy": &agent.Agy{}}
	limited := map[string]config.Limit{"claude": {Until: time.Now().Add(time.Hour)}}
	for _, c := range []struct {
		name   string
		list   []string
		paused map[string]config.Limit
		id     string
		err    string
	}{
		{"claude", []string{"claude:claude-opus-5-5"}, nil, "claude:claude-opus-5-5", ""},
		{"past a provider with no interactive session", []string{"agy:gemini-4-neon", "claude:claude-opus-5-5"}, nil, "claude:claude-opus-5-5", ""},
		{"past a model at a limit", []string{"claude:claude-opus-5-5", "claude:claude-sonnet-5-5"}, map[string]config.Limit{"claude:opus": {Model: "claude:claude-opus-5-5", Until: time.Now().Add(time.Hour)}}, "claude:claude-sonnet-5-5", ""},
		{"agy has no interactive session", []string{"agy:gemini-4-neon"}, nil, "", "agy has no interactive session"},
		{"no backend", []string{"ollama:llama-5"}, nil, "", `no "ollama" provider`},
		{"every model at a limit", []string{"claude:claude-opus-5-5"}, limited, "", "claude:claude-opus-5-5 is at the claude usage limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var model string
			cmd, id, err := ownerCommand(backends, c.list, c.paused, func(_, m string) agent.Spec {
				model = m
				return agent.Spec{Dir: "/repo", Model: m, Env: []string{"K=v"}, Sandbox: &agent.Sandbox{}}
			})
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) || strings.Contains(err.Error(), "\n") {
					t.Fatalf("ownerCommand(%q) = %v; want one line saying %q", c.list, err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			_, want := agentrun.Split(c.id)
			if id != c.id || model != want || !slices.Contains(cmd.Args, want) {
				t.Errorf("session on %q for model %q, args %q; want %q", id, model, cmd.Args, c.id)
			}
			if cmd.Dir != "/repo" || !slices.Contains(cmd.Env, "K=v") {
				t.Errorf("dir %q, env has K=v: %t; want the spec's", cmd.Dir, slices.Contains(cmd.Env, "K=v"))
			}
		})
	}
}

// A SIGTERM sent to factory plan reaches its Claude child, and runOwner
// returns once the child has ended.
func TestRunOwnerForwardsSIGTERM(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	ready, got := filepath.Join(dir, "ready"), filepath.Join(dir, "got")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // a child that never gets ready
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", `trap 'echo term > "$1"; exit 0' TERM; touch "$2"; while :; do sleep 0.1; done`, "sh", got, ready)
	go func() {
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(ready); err == nil {
				// The child is running, so runOwner catches SIGTERM by now.
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	terminated, err := runOwner(cmd)
	if err != nil || !terminated {
		t.Fatalf("runOwner = %v, %v; want true, nil", terminated, err)
	}
	if b, err := os.ReadFile(got); err != nil || strings.TrimSpace(string(b)) != "term" {
		t.Errorf("the child did not get SIGTERM: %q, %v", b, err)
	}
}

// recordingBackend has an interactive session that records its spec.
type recordingBackend struct {
	agent.Backend
	spec agent.Spec
}

func (b *recordingBackend) Interactive(s agent.Spec) (*exec.Cmd, error) {
	b.spec = s
	cmd := exec.Command("true")
	cmd.Dir = s.Dir
	return cmd, nil
}

// factory plan runs the planner in a clone of origin's default branch as
// fetched when it starts, not in the lead's checkout, which it leaves as it
// was; its door still reads the lead's repo, and the clone goes when the
// session ends, whether it ran or not.
func TestPlanSessionRunsInAFreshCloneOfOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.com")
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(dir, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		git(dir, "add", "f")
		git(dir, "commit", "-q", "-m", content)
	}
	tmp := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", tmp)
	project := filepath.Join(tmp, "projects", "test")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	origin, lead, other := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "app"), filepath.Join(tmp, "other")
	git(tmp, "init", "-q", "--bare", "-b", "main", origin)
	git(tmp, "clone", "-q", origin, lead)
	git(lead, "checkout", "-q", "-b", "main")
	// Match the journal exclusions installed by factory init.
	if err := os.WriteFile(filepath.Join(lead, ".gitignore"), []byte(".factory/events.jsonl\n.factory/events.jsonl.lock\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(lead, "add", ".gitignore")
	commit(lead, "old")
	git(lead, "push", "-q", "origin", "main")
	git(tmp, "clone", "-q", origin, other)
	commit(other, "new")
	git(other, "push", "-q", "origin", "main")
	// The lead is behind origin, on a branch of their own, with an edit.
	git(lead, "checkout", "-q", "-b", "mine")
	if err := os.WriteFile(filepath.Join(lead, "f"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := git(lead, "show-ref", "--heads") + "\n" + git(lead, "rev-parse", "HEAD") + "\n" + git(lead, "status", "--porcelain")

	cfg := &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:m"}}}
	r := dispatch.NewRepo(lead, cfg)
	r.SetFacts(dispatch.Facts{Branch: "main"})
	be := &recordingBackend{}
	backends := map[string]agent.Backend{"claude": be}
	var during string
	err := planSession(context.Background(), r, backends, nil, "/plugin", "/bin/factory", "a goal", func(cmd *exec.Cmd) (bool, error) {
		b, err := os.ReadFile(filepath.Join(cmd.Dir, "f"))
		if err != nil {
			return false, err
		}
		during = string(b)
		const msg = `{"type":"assistant","message":{"id":"a","model":"claude-opus-5-6","usage":{"input_tokens":42}}}`
		if err := os.WriteFile(filepath.Join(project, be.spec.SessionID+".jsonl"), []byte(msg), 0o600); err != nil {
			return false, err
		}
		return false, cmd.Run()
	})
	if err != nil {
		t.Fatal(err)
	}
	clone := be.spec.Dir
	if clone == "" || clone == lead || during != "new" {
		t.Errorf("session in %q reading f = %q; want a clone of origin's main reading %q", clone, during, "new")
	}
	if want := []string{"/bin/factory", "mcp", "--repo", lead, "--model", "claude:m"}; !slices.Equal(be.spec.MCP["factory"], want) {
		t.Errorf("door %q, want %q", be.spec.MCP["factory"], want)
	}
	if _, err := os.Stat(clone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("clone %s left after the session: %v", clone, err)
	}
	after := git(lead, "show-ref", "--heads") + "\n" + git(lead, "rev-parse", "HEAD") + "\n" + git(lead, "status", "--porcelain")
	if after != before {
		t.Errorf("lead's checkout went from\n%s\nto\n%s", before, after)
	}
	log, err := r.Log.Read()
	if err != nil || len(log) != 2 || log[0].Event != events.PlanStarted || log[1].Event != events.PlanEnded ||
		log[0].Run != log[1].Run || log[1].Usage == nil || log[1].Usage.Input != 42 || log[1].Pricing == nil {
		t.Fatalf("planning journal = %+v, %v", log, err)
	}

	t.Run("removed when the session does not start", func(t *testing.T) {
		be := &recordingBackend{}
		err := planSession(context.Background(), r, map[string]agent.Backend{"claude": be}, nil, "/plugin", "/bin/factory", "", func(*exec.Cmd) (bool, error) {
			return false, errors.New("no terminal")
		})
		if err == nil || be.spec.Dir == "" {
			t.Fatalf("planSession = %v in %q; want an error after the clone was made", err, be.spec.Dir)
		}
		if _, err := os.Stat(be.spec.Dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("clone %s left after a failed session: %v", be.spec.Dir, err)
		}
	})

	// Claude Code asks the lead to trust each new folder, so every session
	// is in the one they trusted the first time.
	t.Run("the same folder every session", func(t *testing.T) {
		be := &recordingBackend{}
		err := planSession(context.Background(), r, map[string]agent.Backend{"claude": be}, nil, "/plugin", "/bin/factory", "", func(cmd *exec.Cmd) (bool, error) {
			return false, cmd.Run()
		})
		if err != nil {
			t.Fatal(err)
		}
		if be.spec.Dir != clone {
			t.Errorf("second session in %s, want the first's %s", be.spec.Dir, clone)
		}
	})

	t.Run("refused while another session runs", func(t *testing.T) {
		var second error
		err := planSession(context.Background(), r, map[string]agent.Backend{"claude": &recordingBackend{}}, nil, "/plugin", "/bin/factory", "", func(cmd *exec.Cmd) (bool, error) {
			second = planSession(context.Background(), r, map[string]agent.Backend{"claude": &recordingBackend{}}, nil, "/plugin", "/bin/factory", "", func(*exec.Cmd) (bool, error) {
				return false, errors.New("a second session ran")
			})
			if _, err := os.Stat(filepath.Join(cmd.Dir, "f")); err != nil {
				return false, fmt.Errorf("the second session touched the first's clone: %w", err)
			}
			return false, cmd.Run()
		})
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(second, dispatch.ErrPlanRunning) {
			t.Errorf("second session = %v, want %v", second, dispatch.ErrPlanRunning)
		}
	})
}
