package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/plugin"
)

// evalCase is a judgment eval: a situation recorded from a real run, replayed
// on the current skills, and what a good answer looks like. Its directory
// under testdata/eval holds case.json and the files the run had next to its
// brief.
type evalCase struct {
	Skill   string   `json:"skill"`   // implement-bead or review-pr
	Source  string   `json:"source"`  // the bead and run it was recorded from
	Context string   `json:"context"` // what the run had already found, if the replay starts midway
	Want    []string `json:"want"`    // the outcomes (author) or verdicts (reviewer) that pass
	Rubric  string   `json:"rubric"`  // for the grader: the situation and what good looks like
	Grade   string   `json:"grade"`   // the result field the grader sees; "" for the whole result
}

// evalSkills is what each skill under eval returns: its schema and the field
// that holds its decision.
var evalSkills = map[string]struct{ schema, decision, model string }{
	"implement-bead": {implementSchema, "outcome", config.DefaultRepo().Models.Implement.First()},
	"review-pr":      {reviewSchema, "verdict", config.DefaultRepo().Models.Review.First()},
}

// The replay has only the brief and the files next to it, and reads them:
// no worktree, git, tests or network, so a case costs one short run.
const (
	// The grader sees only the rubric and a short JSON. Sonnet graded the
	// seed cases' known good and bad answers right every time; haiku once
	// passed a question it called jargon.
	evalGrader   = "sonnet"
	evalMaxTurns = 20
	evalPrompt   = "This run replays a recorded situation to evaluate your judgment. " +
		"Only the brief and the files next to it are here, and you have only Read, Grep and Glob: " +
		"the worktree, git, the test command, GitHub and other skills are not available, so do not try them. " +
		"Take the brief's head as the worktree's head, and assume its test command passes there " +
		"unless these files show otherwise. Return the result you would return in the real run."
)

// TestEval replays each case on the embedded skills with the model the
// dispatcher uses for that skill, checks the decision, and has a fresh model
// grade the result against the case's rubric. It costs real tokens, so
// it runs only with FACTORY_EVAL=1; CI sets it when skills change.
func TestEval(t *testing.T) {
	if os.Getenv("FACTORY_EVAL") == "" {
		t.Skip("set FACTORY_EVAL=1 to replay the judgment evals with claude")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude not installed")
	}
	t.Setenv("FACTORY_HOME", t.TempDir())
	// An empty repo path: no repo's .factory/skills overrides the embedded skills.
	pluginDir, err := plugin.Materialize("eval", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join("testdata", "eval", "*", "case.json"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for _, p := range dirs {
		name := filepath.Base(filepath.Dir(p))
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runEval(t, filepath.Dir(p), pluginDir)
		})
	}
}

func runEval(t *testing.T, src, pluginDir string) {
	t.Helper()
	var c evalCase
	b, err := os.ReadFile(filepath.Join(src, "case.json"))
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		t.Fatalf("case.json: %v", err)
	}
	sk, ok := evalSkills[c.Skill]
	if !ok || len(c.Want) == 0 || c.Rubric == "" {
		t.Fatalf("case.json needs a skill in evalSkills, want and rubric: %+v", c)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "case.json")) // the answer key is not for the agent
	sys := evalPrompt
	if c.Context != "" {
		sys += "\n\n" + c.Context
	}
	tools := []string{"Read", "Grep", "Glob"}
	// The provider of the pinned model picks the backend, as in the
	// dispatcher; Claude is the only one so far.
	provider, model := agent.Split(sk.model)
	if provider != "claude" {
		t.Fatalf("no eval backend for provider %q of %s", provider, sk.model)
	}
	spec := agent.Spec{Dir: dir, Model: model, Skill: c.Skill, Prompt: filepath.Join(dir, "brief.md"),
		JSONSchema: sk.schema, MaxTurns: evalMaxTurns, AddDirs: []string{pluginDir}, PluginDir: pluginDir,
		Confined: true, Tools: tools, AllowedTools: tools, SystemPrompt: sys,
		LogPath: filepath.Join(t.TempDir(), "run.log")}
	cl := &agent.Claude{}
	run, err := cl.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	t.Logf("%s: %s, $%.2f", c.Source, sk.model, res.Usage.CostUSD)
	if res.Structured == nil {
		t.Fatalf("no result (exit %d): %.500s", res.ExitCode, res.Text)
	}
	var got map[string]any
	if err := json.Unmarshal(res.Structured, &got); err != nil {
		t.Fatal(err)
	}
	if d, _ := got[sk.decision].(string); !slices.Contains(c.Want, d) {
		t.Errorf("%s %q, want one of %q\n%s", sk.decision, d, c.Want, res.Structured)
		return // a wrong decision fails the case; no need to grade it
	}
	graded := res.Structured
	if c.Grade != "" {
		if graded, err = json.Marshal(got[c.Grade]); err != nil {
			t.Fatal(err)
		}
	}
	verdict, err := cl.Ask(context.Background(), dir, evalGrader, gradePrompt(c.Rubric, graded))
	if err != nil {
		t.Fatal(err)
	}
	if !readGrade(verdict) {
		t.Errorf("the grader failed it: %s\n%s", verdict, res.Structured)
	}
}

func gradePrompt(rubric string, result []byte) string {
	return fmt.Sprintf(`You grade one decision by an AI agent in a software factory. Here is the situation and what a good answer looks like:

%s

What the agent returned, as JSON:

%s

Grade only against the description above. Reply with PASS or FAIL on the first line, then one sentence why.`, rubric, result)
}

// readGrade reads the grader's reply, which starts with PASS or FAIL.
func readGrade(reply string) bool {
	w := strings.FieldsFunc(reply, func(r rune) bool { return !unicode.IsLetter(r) })
	return len(w) > 0 && w[0] == "PASS"
}

func TestReadGrade(t *testing.T) {
	for _, tt := range []struct {
		name, reply string
		pass        bool
	}{
		{"pass", "PASS\nThe item is answered.", true},
		{"bold", "**PASS**\nfine", true},
		{"same line", "PASS: the item is answered.", true},
		{"fail", "FAIL\nIt asks the lead.", false},
		{"pass inside a sentence", "It does not PASS.\n", false},
		{"empty", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := readGrade(tt.reply); got != tt.pass {
				t.Errorf("readGrade(%q) = %v, want %v", tt.reply, got, tt.pass)
			}
		})
	}
}
