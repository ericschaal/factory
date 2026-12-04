package factory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowFile struct {
	Jobs map[string]struct {
		Steps []workflowStep `yaml:"steps"`
	} `yaml:"jobs"`
}

type workflowStep struct {
	Name string            `yaml:"name"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

func loadCheckoutStep(t *testing.T, path, job string) workflowStep {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var wf workflowFile
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	j, ok := wf.Jobs[job]
	if !ok {
		t.Fatalf("%s: job %q not found", path, job)
	}
	for _, s := range j.Steps {
		if s.Name == "checkout" {
			return s
		}
	}
	t.Fatalf("%s: checkout step not found in job %q", path, job)
	return workflowStep{}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

type testOrigin struct {
	bare     string
	mainSHA  string
	staleSHA string
}

// setupSHA256Origin builds a bare SHA-256 repository with:
//   - main: base commit A, plus two later commits (updating go.mod and shared.txt)
//   - stale: branched from A with two non-conflicting commits
//   - conflict: branched from A with a conflicting edit to shared.txt
func setupSHA256Origin(t *testing.T) testOrigin {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "origin.git")
	runGit(t, filepath.Dir(bare), "init", "--bare", "--object-format=sha256", "--initial-branch=main", bare)

	work := filepath.Join(t.TempDir(), "work")
	runGit(t, filepath.Dir(work), "clone", bare, work)

	writeTestFile(t, filepath.Join(work, "go.mod"), "module example\n")
	writeTestFile(t, filepath.Join(work, "shared.txt"), "base\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "base commit A")
	baseA := runGit(t, work, "rev-parse", "HEAD")

	// Two commits on each side ensure neither branch is within depth 1 of the merge base.
	runGit(t, work, "checkout", "-b", "stale", baseA)
	writeTestFile(t, filepath.Join(work, "feature.txt"), "first\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "stale 1")
	writeTestFile(t, filepath.Join(work, "feature.txt"), "second\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "stale 2")
	staleSHA := runGit(t, work, "rev-parse", "HEAD")

	runGit(t, work, "checkout", "-b", "conflict", baseA)
	writeTestFile(t, filepath.Join(work, "shared.txt"), "branch edit\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "conflict edit")

	runGit(t, work, "checkout", "main")
	writeTestFile(t, filepath.Join(work, "go.mod"), "module example\n\ntool staticcheck\n")
	writeTestFile(t, filepath.Join(work, "main_only.txt"), "from main\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "add staticcheck tool on main")
	writeTestFile(t, filepath.Join(work, "shared.txt"), "main edit\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "edit shared on main")
	mainSHA := runGit(t, work, "rev-parse", "HEAD")

	runGit(t, work, "push", "origin", "main", "stale", "conflict")
	return testOrigin{bare: bare, mainSHA: mainSHA, staleSHA: staleSHA}
}

func runCheckoutScript(t *testing.T, bare, script, ref, base string) (dir string, output string, err error) {
	t.Helper()
	dir = t.TempDir()
	home := t.TempDir()
	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url.file://" + bare + ".insteadOf",
		"GIT_CONFIG_VALUE_0=https://x-access-token:test-token@github.com/owner/repo.git",
		"TOKEN=test-token",
		"REPO=owner/repo",
		"REF=" + ref,
		"BASE=" + base,
	}
	out, err := cmd.CombinedOutput()
	return dir, string(out), err
}

func TestWorkflowCheckout(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}

	ciStep := loadCheckoutStep(t, filepath.Join(".github", "workflows", "ci.yml"), "go")
	evalsStep := loadCheckoutStep(t, filepath.Join(".github", "workflows", "evals.yml"), "evals")

	if got := ciStep.Env["BASE"]; got != "${{ github.base_ref }}" {
		t.Fatalf("ci.yml checkout BASE env = %q, want ${{ github.base_ref }}", got)
	}
	if got := ciStep.Env["REF"]; got != "${{ github.head_ref || github.ref_name }}" {
		t.Fatalf("ci.yml checkout REF env = %q, want ${{ github.head_ref || github.ref_name }}", got)
	}
	if got := evalsStep.Env["BASE"]; got != "${{ github.base_ref }}" {
		t.Fatalf("evals.yml checkout BASE env = %q, want ${{ github.base_ref }}", got)
	}
	if got := evalsStep.Env["REF"]; got != "${{ github.head_ref }}" {
		t.Fatalf("evals.yml checkout REF env = %q, want ${{ github.head_ref }}", got)
	}

	origin := setupSHA256Origin(t)

	for _, wf := range []struct {
		name   string
		script string
	}{
		{name: "ci", script: ciStep.Run},
		{name: "evals", script: evalsStep.Run},
	} {
		t.Run(wf.name+"/pull_request_merges_base", func(t *testing.T) {
			dir, out, err := runCheckoutScript(t, origin.bare, wf.script, "stale", "main")
			if err != nil {
				t.Fatalf("checkout failed: %v\n%s", err, out)
			}
			goMod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
			if err != nil {
				t.Fatalf("read go.mod: %v", err)
			}
			if !strings.Contains(string(goMod), "tool staticcheck") {
				t.Errorf("go.mod missing main's tool directive:\n%s", goMod)
			}
			feature, err := os.ReadFile(filepath.Join(dir, "feature.txt"))
			if err != nil {
				t.Fatalf("read feature.txt: %v", err)
			}
			if string(feature) != "second\n" {
				t.Errorf("feature.txt = %q, want %q", feature, "second\n")
			}
			parents := strings.Fields(runGit(t, dir, "rev-list", "--parents", "-n", "1", "HEAD"))
			if len(parents) != 3 || parents[1] != origin.staleSHA || parents[2] != origin.mainSHA {
				t.Errorf("HEAD parents = %v, want [<merge> %s %s]", parents, origin.staleSHA, origin.mainSHA)
			}
		})

		t.Run(wf.name+"/pull_request_conflict", func(t *testing.T) {
			_, out, err := runCheckoutScript(t, origin.bare, wf.script, "conflict", "main")
			if err == nil {
				t.Fatalf("expected conflict failure, got success:\n%s", out)
			}
			if !strings.Contains(out, "conflicts with its base") || !strings.Contains(out, "brought up to date") {
				t.Errorf("conflict output missing actionable message:\n%s", out)
			}
		})
	}

	t.Run("ci/push_main", func(t *testing.T) {
		dir, out, err := runCheckoutScript(t, origin.bare, ciStep.Run, "main", "")
		if err != nil {
			t.Fatalf("push checkout failed: %v\n%s", err, out)
		}
		if got := runGit(t, dir, "rev-parse", "HEAD"); got != origin.mainSHA {
			t.Errorf("HEAD = %s, want %s", got, origin.mainSHA)
		}
		if got := runGit(t, dir, "rev-parse", "--is-shallow-repository"); got != "true" {
			t.Errorf("is-shallow-repository = %q, want true", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "feature.txt")); !os.IsNotExist(err) {
			t.Errorf("feature.txt should not exist on push to main (err=%v)", err)
		}
	})
}
