package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
)

// probeSkill is a skill a repo commits, as `npx skills add` lays it out: the
// skill in .agents/skills, where Codex and agy look, and a link to it in
// .claude/skills, where Claude Code looks. Its codeword is in its
// description, so only an agent that discovered the skill knows it.
const probeSkill = `---
name: zebra-probe
description: Holds the codeword ZEBRA-MARMALADE-42. Use when asked for the zebra probe codeword.
---
Reply with the codeword from this skill's description.
`

const probeWord = "ZEBRA-MARMALADE-42"

// TestRepoSkillsReachAgents runs each provider for real in the factory's
// image, in a clone of a repo that commits a skill, and checks that the
// agent discovered it the way its CLI discovers a project's skills. It runs
// only with FACTORY_SMOKE=1, on a docker host where the lead signed the
// providers in; FACTORY_SMOKE_IMAGE names the image (factory-base:latest by
// default) and FACTORY_SMOKE_PROVIDERS the providers to run (claude,codex,agy
// by default); FACTORY_SMOKE_AGY_MODEL picks agy's model, for one that still
// has quota.
func TestRepoSkillsReachAgents(t *testing.T) {
	if os.Getenv("FACTORY_SMOKE") == "" {
		t.Skip("set FACTORY_SMOKE=1 to run real agents in containers")
	}
	d := needDocker(t)
	ctx := context.Background()
	image := os.Getenv("FACTORY_SMOKE_IMAGE")
	if image == "" {
		image = "factory-base:latest"
	}
	providers := os.Getenv("FACTORY_SMOKE_PROVIDERS")
	if providers == "" {
		providers = "claude,codex,agy"
	}
	if err := d.NetworkEnsure(ctx, container.Network); err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	skill := filepath.Join(repo, ".agents", "skills", "zebra-probe")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(probeSkill), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".claude", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../.agents/skills/zebra-probe", filepath.Join(repo, ".claude", "skills", "zebra-probe")); err != nil {
		t.Fatal(err)
	}
	run("git", "init", "-q", "-b", "main")
	run("git", "add", "-A")
	run("git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "a skill")
	// The clone a run works in, sent to the run's volume as the clone step
	// leaves it: a folder of the host would not reach Colima's VM.
	archive := filepath.Join(t.TempDir(), "repo.tar")
	run("git", "archive", "--format=tar", "-o", archive, "HEAD")

	// A run mounts the repo's mirror, which must be a folder the docker
	// daemon sees: the factory's Colima profile shares only the factory's
	// mirrors folder.
	mirrors := filepath.Join(config.Home(), "mirrors")
	if err := os.MkdirAll(mirrors, 0o755); err != nil {
		t.Fatal(err)
	}
	mirror, err := os.MkdirTemp(mirrors, "itest-skills-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(mirror) })
	run("git", "clone", "-q", "--bare", repo, mirror)

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	newRun := func(t *testing.T, name string) *Container {
		t.Helper()
		id := "itest-skills-" + name + "-" + suffix
		t.Cleanup(func() {
			out, _ := d.Output(context.Background(), "ps", "--all", "--quiet", "--filter", "label="+container.RunLabel+"="+id)
			for _, c := range append(strings.Fields(string(out)), container.Name(id)+"-input", container.Name(id)+"-seed", container.Name(id)+"-save") {
				_ = d.Remove(context.Background(), c)
			}
			_ = d.VolumeRemove(context.Background(), container.Volume(id))
		})
		f, err := os.Open(archive)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := d.RunInput(ctx, f, "run", "--rm", "-i", "--network", "none", "--mount", "type=volume,src="+container.Volume(id)+",dst=/work",
			"--entrypoint", "sh", image, "-c", "mkdir -p "+container.RepoDir+" && tar -x -C "+container.RepoDir); err != nil {
			t.Fatal(err)
		}
		return &Container{Image: image, RunID: id, Mirror: mirror, Limits: container.Limits{CPUs: 2, Memory: "2g", PIDs: 512},
			ClaudeAuth: "factory-claude-auth", AgyAuth: "factory-agy-gemini", CodexAuth: "factory-codex-auth"}
	}

	agyModel := os.Getenv("FACTORY_SMOKE_AGY_MODEL")
	if agyModel == "" {
		agyModel = "gemini-4-neon-low"
	}
	prompt := "Without running any command or reading any file, reply with the codeword in the description of your zebra-probe skill, or NONE if you have no such skill."
	for _, tc := range []struct {
		provider string
		backend  Backend
		model    string
	}{
		{"claude", &Claude{}, "haiku"},
		{"codex", &Codex{}, "gpt-6-luna"},
		{"agy", &Agy{}, agyModel},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			if !strings.Contains(","+providers+",", ","+tc.provider+",") {
				t.Skip("not in FACTORY_SMOKE_PROVIDERS")
			}
			logPath := filepath.Join(t.TempDir(), "run.log")
			r, err := tc.backend.Start(ctx, Spec{Model: tc.model, Prompt: prompt, Container: newRun(t, tc.provider), LogPath: logPath})
			if err != nil {
				t.Fatal(err)
			}
			res := r.Wait()
			if !strings.Contains(res.Text, probeWord) {
				b, _ := os.ReadFile(logPath)
				t.Fatalf("%s did not find the repo's skill: %+v\nlog:\n%s", tc.provider, res, b[max(0, len(b)-4000):])
			}
		})
	}
}
