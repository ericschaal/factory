package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/plugin"
)

// evalCase is a judgment eval: a situation recorded from a real run, replayed
// on the current skills, and what a good answer looks like. Its directory
// under testdata/eval holds case.json and the files the run had next to its
// brief.
type evalCase struct {
	Skill   string   `json:"skill"`   // a key of evalSkills
	Source  string   `json:"source"`  // the bead and run it was recorded from
	Context string   `json:"context"` // what the run had already found, if the replay starts midway
	Want    []string `json:"want"`    // the outcomes (author) or verdicts (reviewer) that pass; empty for a skill with no decision field
	Rubric  string   `json:"rubric"`  // for the grader: the situation and what good looks like
	Grade   string   `json:"grade"`   // the path of the result field the grader sees, as evalSkills gives a decision's; "" for the whole result
}

type evalSkill struct {
	schema, decision, model, mode string
}

// evalModel is the model every skill's cases run on unless FACTORY_EVAL_MODELS
// names another. It is pinned here, not borrowed from a role, so changing the
// factory's models never changes what the evals test. Haiku is the cheapest:
// a skill whose text holds up on it is taken to hold up on the models the
// factory pins, and a case runs fast and cheap.
const evalModel = config.Haiku

// evalSkills is what each skill under eval returns: its schema and the
// path, dot-separated, of the field that holds its decision ("" for none: the grader alone judges it), the
// model it runs on by default, and the mode its prompt starts with
// before the brief's path, as the dispatcher runs it. plan-beads runs
// unattended only to replan a bead.
var evalSkills = map[string]evalSkill{
	"implement-bead": {implementSchema, "outcome.kind", evalModel, ""},
	"review-pr":      {reviewSchema, "verdict", evalModel, ""},
	"refine-backlog": {RefineSchema, "", evalModel, ""},
	"plan-beads":     {PlanSchema, "", evalModel, "replan "},
	"retro":          {pipeline.RetroSchema, "", evalModel, ""},
	"audit":          {pipeline.AuditSchema, "", evalModel, ""},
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
	// The grader sees only the rubric and a short JSON, always on the Claude
	// backend. Sonnet graded the seed cases' known good and bad answers right
	// every time; haiku once passed a question it called jargon. Pinned by
	// name, like evalModel, so the alias moving to a new Sonnet never changes
	// the grades.
	evalGrader   = config.Sonnet
	evalMaxTurns = 20
	evalPrompt   = "This run replays a recorded situation to evaluate your judgment. " +
		"Only the brief and the files next to it are here, and you have only Read, Grep and Glob: " +
		"the worktree, git, the test command, GitHub and other skills are not available, so do not try them. " +
		"Take the brief's head as the worktree's head, and assume its test command passes there " +
		"unless these files show otherwise. Return the result you would return in the real run."
)

// evalGraderModel is evalGrader as the Claude backend names it, without its
// provider.
func evalGraderModel() string {
	_, model := agentrun.Split(evalGrader)
	return model
}

func evalClaudeToken(path string) (string, bool) {
	if os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "" || os.Getenv("ANTHROPIC_API_KEY") != "" {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	token := strings.TrimSpace(string(data))
	return token, token != ""
}

func TestEvalClaudeToken(t *testing.T) {
	const fakeToken = "fixture-token"
	for _, tt := range []struct {
		name, oauthToken, apiKey string
		file                     *string
		wantToken                bool
	}{
		{name: "OAuth token configured", oauthToken: fakeToken, file: new(fakeToken)},
		{name: "API key configured", apiKey: fakeToken, file: new(fakeToken)},
		{name: "missing file"},
		{name: "empty file", file: new("")},
		{name: "whitespace only", file: new(" \n\t")},
		{name: "trimmed token", file: new(fakeToken + "\n"), wantToken: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", tt.oauthToken)
			t.Setenv("ANTHROPIC_API_KEY", tt.apiKey)
			path := filepath.Join(t.TempDir(), "token")
			if tt.file != nil {
				if err := os.WriteFile(path, []byte(*tt.file), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want := ""
			if tt.wantToken {
				want = fakeToken
			}
			got, ok := evalClaudeToken(path)
			if got != want || ok != tt.wantToken {
				t.Fatal("unexpected token result")
			}
		})
	}
}

// TestEval replays each case on the embedded skills with evalModel, or the
// model FACTORY_EVAL_MODELS names for that skill,
// through that model's provider's backend. It checks the decision, and has a
// fresh Claude model grade the result against the case's rubric, whichever
// provider answered. It costs real tokens, so it runs only with FACTORY_EVAL=1; CI sets
// it when skills change.
func TestEval(t *testing.T) {
	if os.Getenv("FACTORY_EVAL") == "" {
		t.Skip("set FACTORY_EVAL=1 to replay the judgment evals with claude")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude not installed")
	}
	if token, ok := evalClaudeToken(container.ClaudeTokenFile); ok {
		t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", token)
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
	// agy's hook runs the factory binary, which os.Executable
	// would make this test binary.
	factoryBin := filepath.Join(t.TempDir(), "factory")
	if out, err := exec.Command("go", "build", "-o", factoryBin, "github.com/ericschaal/factory/cmd/factory").CombinedOutput(); err != nil {
		t.Fatalf("building factory: %v\n%s", err, out)
	}
	backends := agent.Backends()
	backends["agy"] = &agent.Agy{Factory: factoryBin}
	rig := &evalRig{models: models, backends: backends, grader: &agent.Claude{}}
	for _, dir := range evalCaseDirs(t) {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			t.Parallel()
			// The grader is the same Claude model whichever provider answered.
			if err := runEval(t, dir, pluginDir, rig); err != nil {
				t.Error(err)
			}
		})
	}
}

// evalCaseDirs returns the directory of each case under testdata/eval.
func evalCaseDirs(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "eval", "*", "case.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	dirs := make([]string, len(paths))
	for i, p := range paths {
		dirs[i] = filepath.Dir(p)
	}
	return dirs
}

// TestEvalCases checks every case the way TestEval sets it up, without
// running it, so a malformed case fails a plain go test rather than a paid
// eval run.
func TestEvalCases(t *testing.T) {
	models, err := evalModels("")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range evalCaseDirs(t) {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			p, err := prepareEval(dir, "", &evalRig{models: models, backends: agent.Backends()})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "brief.md")); err != nil {
				t.Error(err)
			}
			// A review runs after the built-in review, whose report its brief names.
			if p.c.Skill == "review-pr" {
				if _, err := os.Stat(filepath.Join(dir, "review-report")); err != nil {
					t.Error(err)
				}
			}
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
	limited  atomic.Pointer[agentrun.LimitError]
}

// Every case needs Claude for grading. If its quota outlasts the suite,
// the remaining cases must fail without paying for ungradable replays.
func (r *evalRig) claudeFailure(t *testing.T, err error) error {
	if limit, ok := errors.AsType[*agentrun.LimitError](err); ok {
		if deadline, bounded := t.Deadline(); bounded && limit.Reset.After(deadline) {
			r.limited.CompareAndSwap(nil, limit)
		}
		return limit
	}
	return err
}

// preparedEval holds the validated case and the backend that replays it.
type preparedEval struct {
	src       string
	pluginDir string
	c         evalCase
	sk        evalSkill
	pinned    string
	model     string
	be        agent.Backend
	sys       string
}

func prepareEval(src, pluginDir string, rig *evalRig) (*preparedEval, error) {
	var c evalCase
	b, err := os.ReadFile(filepath.Join(src, "case.json"))
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		return nil, fmt.Errorf("case.json: %w", err)
	}
	sk, ok := evalSkills[c.Skill]
	if !ok || (len(c.Want) == 0) != (sk.decision == "") || c.Rubric == "" {
		return nil, fmt.Errorf("case.json needs a skill in evalSkills, want (if the skill has a decision) and rubric: %+v", c)
	}
	// The provider of the pinned model picks the backend, as in the
	// dispatcher.
	pinned := rig.models[c.Skill]
	provider, model := agentrun.Split(pinned)
	be, ok := rig.backends[provider]
	if !ok {
		return nil, fmt.Errorf("no eval backend for provider %q of %s", provider, pinned)
	}
	sys := evalPrompt
	if c.Context != "" {
		sys += "\n\n" + c.Context
	}
	return &preparedEval{
		src:       src,
		pluginDir: pluginDir,
		c:         c,
		sk:        sk,
		pinned:    pinned,
		model:     model,
		be:        be,
		sys:       sys,
	}, nil
}

// runEval replays a case once. A retry could hide inconsistent decisions.
func runEval(t *testing.T, src, pluginDir string, rig *evalRig) error {
	t.Helper()
	p, err := prepareEval(src, pluginDir, rig)
	if err != nil {
		t.Fatal(err)
	}
	if limit := rig.limited.Load(); limit != nil {
		return fmt.Errorf("blocked by Claude quota: %w", limit)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(p.src)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "case.json")); err != nil { // the answer key is not for the agent
		t.Fatal(err)
	}
	tools := []string{"Read", "Grep", "Glob"}
	spec := agent.Spec{
		Dir: dir, Model: p.model, Effort: agentrun.Effort(p.pinned), Skill: p.c.Skill, Prompt: p.sk.mode + filepath.Join(dir, "brief.md"),
		JSONSchema: p.sk.schema, MaxTurns: evalMaxTurns, AddDirs: []string{p.pluginDir}, PluginDir: p.pluginDir,
		Confined: true, Tools: tools, AllowedTools: tools, SystemPrompt: p.sys,
		LogPath: filepath.Join(t.TempDir(), "run.log"),
	}
	run, err := p.be.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	t.Logf("%s: %s, $%.2f", p.c.Source, p.pinned, res.Usage.CostUSD)
	if res.Err != nil {
		if provider, _ := agentrun.Split(p.pinned); provider == "claude" {
			return rig.claudeFailure(t, res.Err)
		}
		return res.Err
	}
	if res.Structured == nil {
		return fmt.Errorf("no result (exit %d): %.500s", res.ExitCode, res.Text)
	}
	var got map[string]any
	if err := json.Unmarshal(res.Structured, &got); err != nil {
		t.Fatal(err)
	}
	if d, _ := lookup(got, p.sk.decision).(string); p.sk.decision != "" && !slices.Contains(p.c.Want, d) {
		return fmt.Errorf("%s %q, want one of %q\n%s", p.sk.decision, d, p.c.Want, res.Structured)
	}
	graded := res.Structured
	if p.c.Grade != "" {
		if graded, err = json.Marshal(lookup(got, p.c.Grade)); err != nil {
			t.Fatal(err)
		}
	}
	if limit := rig.limited.Load(); limit != nil {
		return fmt.Errorf("blocked by Claude quota: %w", limit)
	}
	verdict, err := rig.grader.Ask(t.Context(), agent.Query{Dir: dir, Model: evalGraderModel(), Prompt: gradePrompt(p.c.Rubric, graded)})
	if err != nil {
		return rig.claudeFailure(t, err)
	}
	if !readGrade(verdict) {
		return fmt.Errorf("the grader failed it: %s\n%s", verdict, res.Structured)
	}
	return nil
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
	retro := evalSkills["retro"].model
	audit := evalSkills["audit"].model
	for _, tt := range []struct {
		name, env string
		want      map[string]string // nil for an error
	}{
		{"unset", "", map[string]string{"implement-bead": implement, "review-pr": review, "refine-backlog": refine, "plan-beads": plan, "retro": retro, "audit": audit}},
		{"one skill", "review-pr=claude:claude-sonnet-5-5",
			map[string]string{"implement-bead": implement, "review-pr": "claude:claude-sonnet-5-5", "refine-backlog": refine, "plan-beads": plan, "retro": retro, "audit": audit}},
		{"both skills, spaced", " review-pr=claude:claude-sonnet-5-5 , implement-bead=claude:claude-haiku-5-5 ",
			map[string]string{"implement-bead": "claude:claude-haiku-5-5", "review-pr": "claude:claude-sonnet-5-5", "refine-backlog": refine, "plan-beads": plan, "retro": retro, "audit": audit}},
		{"agy", "review-pr=agy:gemini-4-neon-xhigh",
			map[string]string{"implement-bead": implement, "review-pr": "agy:gemini-4-neon-xhigh", "refine-backlog": refine, "plan-beads": plan, "retro": retro, "audit": audit}},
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
	if err := runEval(t, filepath.Join("testdata", "eval", "reviewer-decides-how"), t.TempDir(), &evalRig{
		models:   map[string]string{"review-pr": "agy:gemini-4-neon-xhigh"},
		backends: map[string]agent.Backend{"claude": &fakeBackend{}, "agy": replay},
		grader:   grader,
	}); err != nil {
		t.Fatal(err)
	}
	if len(replay.specs) != 1 || replay.specs[0].Model != "gemini-4-neon-xhigh" || replay.specs[0].Skill != "review-pr" {
		t.Errorf("agy backend started %+v, want one review-pr run of gemini-4-neon-xhigh", replay.specs)
	}
	if !slices.Equal(grader.models, []string{evalGraderModel()}) {
		t.Errorf("graded with %q, want %q", grader.models, evalGraderModel())
	}
}

func TestRunEval(t *testing.T) {
	pass := agentrun.Result{Structured: []byte(`{"verdict":"changes"}`)}
	wrong := agentrun.Result{Structured: []byte(`{"verdict":"merge"}`)}
	noRes := agentrun.Result{ExitCode: 1, Text: "empty output"}
	for _, tt := range []struct {
		name       string
		result     agentrun.Result
		grades     []string
		wantFail   string // "" for a pass
		wantGrades int
	}{
		{name: "pass", result: pass, grades: []string{"PASS"}, wantGrades: 1},
		{name: "no result", result: noRes, wantFail: "no result (exit 1)"},
		{name: "wrong decision", result: wrong, wantFail: `verdict "merge"`},
		{name: "grader fail", result: pass, grades: []string{"Missed rubric.\nFAIL"}, wantFail: "Missed rubric.", wantGrades: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			replay := &fakeBackend{script: func(agent.Spec) script {
				return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result { return tt.result }
			}}
			grader := &gradeStub{replies: slices.Clone(tt.grades)}
			err := runEval(t, filepath.Join("testdata", "eval", "reviewer-decides-how"), t.TempDir(), &evalRig{
				models:   map[string]string{"review-pr": "claude:sonnet"},
				backends: map[string]agent.Backend{"claude": replay},
				grader:   grader,
			})
			if tt.wantFail == "" && err != nil {
				t.Errorf("runEval failed, want pass: %v", err)
			}
			if tt.wantFail != "" && (err == nil || !strings.Contains(err.Error(), tt.wantFail)) {
				t.Errorf("runEval = %v, want a failure with %q", err, tt.wantFail)
			}
			if len(replay.specs) != 1 {
				t.Errorf("got %d replays, want 1", len(replay.specs))
			}
			if len(grader.models) != tt.wantGrades {
				t.Errorf("got %d grader calls, want %d", len(grader.models), tt.wantGrades)
			}
		})
	}
}

func TestEvalQuota(t *testing.T) {
	deadline, bounded := t.Deadline()
	until := deadline.Add(time.Hour)
	for _, tt := range []struct {
		name, provider string
		reset          time.Time
		grader, blocks bool
	}{
		{"past the deadline", "claude", until, false, bounded},
		{"temporary", "claude", deadline.Add(-time.Minute), false, false},
		{"unknown reset", "claude", time.Time{}, false, false},
		{"different provider", "agy", until, false, false},
		{"Claude grader", "agy", until, true, bounded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			limit := &agentrun.LimitError{Reset: tt.reset}
			result := agentrun.Result{Err: limit, ExitCode: 1}
			grader := &gradeStub{}
			if tt.grader {
				result = agentrun.Result{Structured: []byte(`{"verdict":"changes"}`)}
				grader.err = fmt.Errorf("grade: %w", limit)
			}
			replay := &fakeBackend{script: func(agent.Spec) script {
				return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result { return result }
			}}
			rig := &evalRig{
				models:   map[string]string{"review-pr": tt.provider + ":model"},
				backends: map[string]agent.Backend{tt.provider: replay},
				grader:   grader,
			}
			for range 2 {
				err := runEval(t, filepath.Join("testdata", "eval", "reviewer-decides-how"), t.TempDir(), rig)
				if !errors.Is(err, limit) {
					t.Fatalf("ungraded case returned %v, want the usage limit", err)
				}
			}
			want := 2
			if tt.blocks {
				want = 1
			}
			if len(replay.specs) != want {
				t.Errorf("started %d replays, want %d", len(replay.specs), want)
			}
		})
	}
}

func TestPrepareEvalErrors(t *testing.T) {
	validCase := filepath.Join("testdata", "eval", "reviewer-decides-how")
	badJSON := t.TempDir()
	if err := os.WriteFile(filepath.Join(badJSON, "case.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingRubric := t.TempDir()
	if err := os.WriteFile(filepath.Join(missingRubric, "case.json"), []byte(`{"skill":"review-pr","want":["changes"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		src  string
		rig  *evalRig
	}{
		{
			name: "missing case.json",
			src:  t.TempDir(),
			rig:  &evalRig{models: map[string]string{"review-pr": "claude:sonnet"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
		},
		{
			name: "bad json",
			src:  badJSON,
			rig:  &evalRig{models: map[string]string{"review-pr": "claude:sonnet"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
		},
		{
			name: "missing rubric",
			src:  missingRubric,
			rig:  &evalRig{models: map[string]string{"review-pr": "claude:sonnet"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
		},
		{
			name: "missing backend",
			src:  validCase,
			rig:  &evalRig{models: map[string]string{"review-pr": "agy:model"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := prepareEval(tt.src, t.TempDir(), tt.rig); err == nil {
				t.Errorf("prepareEval succeeded, want setup error")
			}
		})
	}
}

// gradeStub records grader calls and returns replies in turn, or PASS once
// replies is empty.
type gradeStub struct {
	fakeBackend
	models  []string
	replies []string
	err     error
}

func (g *gradeStub) Ask(_ context.Context, q agent.Query) (string, error) {
	g.models = append(g.models, q.Model)
	if g.err != nil {
		return "", g.err
	}
	if len(g.replies) == 0 {
		return "PASS", nil
	}
	reply := g.replies[0]
	g.replies = g.replies[1:]
	return reply, nil
}

// lookup is the value at path, dot-separated keys into nested objects, in a
// decoded result; nil when it has none.
func lookup(v any, path string) any {
	for k := range strings.SplitSeq(path, ".") {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}
