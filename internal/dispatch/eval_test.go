package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/plugin"
)

// evalCase is a judgment eval: a situation recorded from a real run, replayed
// on the current skills, and what a good answer looks like. Its directory
// under testdata/eval holds case.json and the files the run had next to its
// brief.
type evalCase struct {
	Skill   string   `json:"skill"`   // implement-bead, review-pr, refine-backlog or plan-beads
	Source  string   `json:"source"`  // the bead and run it was recorded from
	Context string   `json:"context"` // what the run had already found, if the replay starts midway
	Want    []string `json:"want"`    // the outcomes (author) or verdicts (reviewer) that pass; empty for a skill with no decision field
	Rubric  string   `json:"rubric"`  // for the grader: the situation and what good looks like
	Grade   string   `json:"grade"`   // the result field the grader sees; "" for the whole result
}

// evalSkills is what each skill under eval returns: its schema and the field
// that holds its decision ("" for none: the grader alone judges it), the
// pinned model it runs on by default, and the mode its prompt starts with
// before the brief's path, as the dispatcher runs it. plan-beads runs
// unattended only to replan a bead.
var evalSkills = map[string]struct{ schema, decision, model, mode string }{
	"implement-bead": {implementSchema, "outcome", config.DefaultRepo().Models.Implement.First(), ""},
	"review-pr":      {reviewSchema, "verdict", config.DefaultRepo().Models.Review.First(), ""},
	"refine-backlog": {RefineSchema, "", config.DefaultRepo().Models.Plan.First(), ""},
	"plan-beads":     {PlanSchema, "", config.DefaultRepo().Models.Plan.First(), "replan "},
}

// evalModels reads FACTORY_EVAL_MODELS, comma-separated skill=model pairs
// such as "review-pr=agy:gemini-4-neon-xhigh", into the pinned model each
// skill's cases run on. A skill it does not name keeps its default.
func evalModels(env string) (map[string]string, error) {
	models := map[string]string{}
	for skill, sk := range evalSkills {
		models[skill] = sk.model
	}
	named := map[string]bool{}
	for pair := range strings.SplitSeq(env, ",") {
		if strings.TrimSpace(pair) == "" {
			continue
		}
		skill, model, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if _, known := evalSkills[skill]; !ok || !known {
			return nil, fmt.Errorf("%q: want skill=provider:model with a skill in %v", pair, slices.Sorted(maps.Keys(evalSkills)))
		}
		if named[skill] {
			return nil, fmt.Errorf("%s named twice", skill)
		}
		named[skill] = true
		provider, id := agentrun.Split(model)
		if _, ok := agent.Backends()[provider]; !ok || id == "" {
			return nil, fmt.Errorf("%s=%s: no eval backend for provider %q", skill, model, provider)
		}
		models[skill] = model
	}
	return models, nil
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
// dispatcher uses for that skill, or the one FACTORY_EVAL_MODELS names,
// through that model's provider's backend. It checks the decision, and has a
// fresh Claude model grade the result against the case's rubric, whichever
// provider answered. It costs real tokens, so it runs only with
// FACTORY_EVAL=1; CI sets it when skills change.
func TestEval(t *testing.T) {
	if os.Getenv("FACTORY_EVAL") == "" {
		t.Skip("set FACTORY_EVAL=1 to replay the judgment evals with claude")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude not installed")
	}
	models, err := evalModels(os.Getenv("FACTORY_EVAL_MODELS"))
	if err != nil {
		t.Fatalf("FACTORY_EVAL_MODELS: %v", err)
	}
	t.Setenv("FACTORY_HOME", t.TempDir())
	// An empty repo path: no repo's .factory/skills overrides the embedded skills.
	pluginDir, err := plugin.Materialize("eval", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// agy's hook runs the factory binary, which os.Executable would make
	// this test binary.
	factoryBin := filepath.Join(t.TempDir(), "factory")
	if out, err := exec.Command("go", "build", "-o", factoryBin, "github.com/ericschaal/factory/cmd/factory").CombinedOutput(); err != nil {
		t.Fatalf("building factory: %v\n%s", err, out)
	}
	backends := agent.Backends()
	backends["agy"] = &agent.Agy{Factory: factoryBin}
	dirs, err := filepath.Glob(filepath.Join("testdata", "eval", "*", "case.json"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for _, p := range dirs {
		name := filepath.Base(filepath.Dir(p))
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The grader is the same Claude model whichever provider answered.
			runEval(t, filepath.Dir(p), pluginDir, evalRig{models, backends, &agent.Claude{}})
		})
	}
}

// evalRig is what replays and grades a case: the pinned model each skill
// runs on, the backends by provider, and the backend whose Ask grades with
// evalGrader.
type evalRig struct {
	models   map[string]string
	backends map[string]agent.Backend
	grader   agent.Backend
}

func runEval(t *testing.T, src, pluginDir string, rig evalRig) {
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
	if !ok || (len(c.Want) == 0) != (sk.decision == "") || c.Rubric == "" {
		t.Fatalf("case.json needs a skill in evalSkills, want (if the skill has a decision) and rubric: %+v", c)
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
	// dispatcher.
	pinned := rig.models[c.Skill]
	provider, model := agentrun.Split(pinned)
	be, ok := rig.backends[provider]
	if !ok {
		t.Fatalf("no eval backend for provider %q of %s", provider, pinned)
	}
	spec := agent.Spec{Dir: dir, Model: model, Skill: c.Skill, Prompt: sk.mode + filepath.Join(dir, "brief.md"),
		JSONSchema: sk.schema, MaxTurns: evalMaxTurns, AddDirs: []string{pluginDir}, PluginDir: pluginDir,
		Confined: true, Tools: tools, AllowedTools: tools, SystemPrompt: sys,
		LogPath: filepath.Join(t.TempDir(), "run.log")}
	run, err := be.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	t.Logf("%s: %s, $%.2f", c.Source, pinned, res.Usage.CostUSD)
	if res.Structured == nil {
		t.Fatalf("no result (exit %d): %.500s", res.ExitCode, res.Text)
	}
	var got map[string]any
	if err := json.Unmarshal(res.Structured, &got); err != nil {
		t.Fatal(err)
	}
	if d, _ := got[sk.decision].(string); sk.decision != "" && !slices.Contains(c.Want, d) {
		t.Errorf("%s %q, want one of %q\n%s", sk.decision, d, c.Want, res.Structured)
		return // a wrong decision fails the case; no need to grade it
	}
	graded := res.Structured
	if c.Grade != "" {
		if graded, err = json.Marshal(got[c.Grade]); err != nil {
			t.Fatal(err)
		}
	}
	verdict, err := rig.grader.Ask(context.Background(), dir, evalGrader, gradePrompt(c.Rubric, graded), "")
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

Grade only against the description above. Give a brief explanation of your reasoning first, then end your reply with a final line that is exactly PASS or FAIL.`, rubric, result)
}

// readGrade reports whether the grader's reply ends with PASS on its last
// non-empty line.
func readGrade(reply string) bool {
	s := strings.TrimSpace(reply)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	w := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	return len(w) == 1 && w[0] == "PASS"
}

func TestReadGrade(t *testing.T) {
	for _, tt := range []struct {
		name, reply string
		pass        bool
	}{
		{"pass", "The item is answered.\nPASS", true},
		{"pass trailing blank lines", "The item is answered.\nPASS\n\n  \n", true},
		{"bare pass", "PASS", true},
		{"bold", "The item is answered.\n**PASS**", true},
		{"fail first then pass", "FAIL\nOn reflection nothing in Bad applies.\nPASS", true},
		{"fail", "It asks the lead.\nFAIL", false},
		{"pass mid-reasoning then fail", "It looks like PASS at first, but it asks the lead.\nFAIL", false},
		{"pass inside last sentence", "It does not PASS.\n", false},
		{"neither pass nor fail", "The item is answered.\nMAYBE", false},
		{"empty", "", false},
		{"whitespace only", " \n\t\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := readGrade(tt.reply); got != tt.pass {
				t.Errorf("readGrade(%q) = %v, want %v", tt.reply, got, tt.pass)
			}
		})
	}
}

func TestEvalModels(t *testing.T) {
	review := evalSkills["review-pr"].model
	implement := evalSkills["implement-bead"].model
	refine := evalSkills["refine-backlog"].model
	plan := evalSkills["plan-beads"].model
	for _, tt := range []struct {
		name, env string
		want      map[string]string // nil for an error
	}{
		{"unset", "", map[string]string{"implement-bead": implement, "review-pr": review, "refine-backlog": refine, "plan-beads": plan}},
		{"one skill", "review-pr=claude:claude-sonnet-5-5",
			map[string]string{"implement-bead": implement, "review-pr": "claude:claude-sonnet-5-5", "refine-backlog": refine, "plan-beads": plan}},
		{"both skills, spaced", " review-pr=claude:claude-sonnet-5-5 , implement-bead=claude:claude-haiku-5-5 ",
			map[string]string{"implement-bead": "claude:claude-haiku-5-5", "review-pr": "claude:claude-sonnet-5-5", "refine-backlog": refine, "plan-beads": plan}},
		{"agy", "review-pr=agy:gemini-4-neon-xhigh",
			map[string]string{"implement-bead": implement, "review-pr": "agy:gemini-4-neon-xhigh", "refine-backlog": refine, "plan-beads": plan}},
		{"provider with no backend", "review-pr=nosuch:some-model", nil},
		{"no provider", "review-pr=claude-sonnet-5-5", nil},
		{"no model", "review-pr=claude:", nil},
		{"unknown skill", "plan-ahead=claude:claude-sonnet-5-5", nil},
		{"no skill", "claude:claude-sonnet-5-5", nil},
		{"skill twice", "review-pr=claude:claude-sonnet-5-5,review-pr=claude:claude-haiku-5-5", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := evalModels(tt.env)
			if tt.want == nil {
				if err == nil {
					t.Errorf("evalModels(%q) = %v, want an error", tt.env, got)
				}
				return
			}
			if err != nil || !maps.Equal(got, tt.want) {
				t.Errorf("evalModels(%q) = %v, %v; want %v", tt.env, got, err, tt.want)
			}
		})
	}
}

// TestEvalReplaysOnTheModelsBackend: a case runs on the backend of its
// skill's pinned model, with the provider's own model id, and the grader
// grades it whichever provider answered.
func TestEvalReplaysOnTheModelsBackend(t *testing.T) {
	replay := &fakeBackend{script: func(agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			return agentrun.Result{Structured: []byte(`{"verdict":"changes"}`)}
		}
	}}
	grader := &gradeStub{}
	runEval(t, filepath.Join("testdata", "eval", "reviewer-decides-how"), t.TempDir(), evalRig{
		models:   map[string]string{"review-pr": "agy:gemini-4-neon-xhigh"},
		backends: map[string]agent.Backend{"claude": &fakeBackend{}, "agy": replay},
		grader:   grader,
	})
	if len(replay.specs) != 1 || replay.specs[0].Model != "gemini-4-neon-xhigh" || replay.specs[0].Skill != "review-pr" {
		t.Errorf("agy backend started %+v, want one review-pr run of gemini-4-neon-xhigh", replay.specs)
	}
	if !slices.Equal(grader.models, []string{evalGrader}) {
		t.Errorf("graded with %q, want %q", grader.models, evalGrader)
	}
}

// gradeStub passes every result it is asked to grade.
type gradeStub struct {
	fakeBackend
	models []string
}

func (g *gradeStub) Ask(_ context.Context, _, model, _, _ string) (string, error) {
	g.models = append(g.models, model)
	return "PASS", nil
}
