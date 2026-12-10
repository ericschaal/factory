package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/pipeline"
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

type evalSkill struct {
	schema, decision, model, mode string
}

// evalSkills is what each skill under eval returns: its schema and the field
// that holds its decision ("" for none: the grader alone judges it), the
// pinned model it runs on by default, and the mode its prompt starts with
// before the brief's path, as the dispatcher runs it. plan-beads runs
// unattended only to replan a bead.
var evalSkills = map[string]evalSkill{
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
	evalGrader      = "sonnet"
	evalMaxTurns    = 20
	evalMaxAttempts = 2
	// evalLimitWait is how long after a usage limit with no reset time
	// the limit line says to rerun.
	evalLimitWait = time.Hour
	evalPrompt      = "This run replays a recorded situation to evaluate your judgment. " +
		"Only the brief and the files next to it are here, and you have only Read, Grep and Glob: " +
		"the worktree, git, the test command, GitHub and other skills are not available, so do not try them. " +
		"Take the brief's head as the worktree's head, and assume its test command passes there " +
		"unless these files show otherwise. Return the result you would return in the real run."
)

// TestEval replays each case on the embedded skills with the model the
// dispatcher uses for that skill, or the one FACTORY_EVAL_MODELS names,
// through that model's provider's backend. It checks the decision, and has a
// fresh Claude model grade the result against the case's rubric, whichever
// provider answered. A failing case is retried once to absorb one-off LLM
// misses. A usage limit is not retried: it stops every case, fails the test
// and prints pipeline.LimitLine once, so the dispatcher reruns the check after
// the reset. It costs real tokens, so it runs only with FACTORY_EVAL=1; CI
// sets it when skills change.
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
	// agy's hook runs the factory binary, which os.Executable
	// would make this test binary.
	factoryBin := filepath.Join(t.TempDir(), "factory")
	if out, err := exec.Command("go", "build", "-o", factoryBin, "github.com/ericschaal/factory/cmd/factory").CombinedOutput(); err != nil {
		t.Fatalf("building factory: %v\n%s", err, out)
	}
	backends := agent.Backends()
	backends["agy"] = &agent.Agy{Factory: factoryBin}
	stop := &evalStop{}
	// After the cases, which run in parallel: near the end of the log the
	// dispatcher reads.
	t.Cleanup(func() { stop.report(os.Stdout, time.Now()) })
	for _, dir := range evalCaseDirs(t) {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			t.Parallel()
			// The grader is the same Claude model whichever provider answered.
			if fail := runEval(t, dir, pluginDir, evalRig{models, backends, &agent.Claude{}, stop}); fail != "" {
				t.Error(fail)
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
			if _, err := prepareEval(dir, "", evalRig{models, agent.Backends(), nil, nil}); err != nil {
				t.Error(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "brief.md")); err != nil {
				t.Error(err)
			}
		})
	}
}

// evalRig is what replays and grades a case: the pinned model each skill
// runs on, the backends by provider, the backend whose Ask grades with
// evalGrader, and the usage limit that stops the cases.
type evalRig struct {
	models   map[string]string
	backends map[string]agent.Backend
	grader   agent.Backend
	stop     *evalStop
}

// evalStop is the usage limit a replay or the grader hit, shared by the
// cases of one run: once one hits it, the cases still to start stop.
type evalStop struct {
	mu    sync.Mutex
	limit *agentrun.LimitError
}

// hit records limit, keeping the latest reset.
func (s *evalStop) hit(limit *agentrun.LimitError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limit == nil || limit.Reset.After(s.limit.Reset) {
		s.limit = limit
	}
}

func (s *evalStop) stopped() *agentrun.LimitError {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit
}

// report prints pipeline.LimitLine on a line of its own when a limit was
// hit, with evalLimitWait from now as the reset when the limit gave none.
func (s *evalStop) report(w io.Writer, now time.Time) {
	limit := s.stopped()
	if limit == nil {
		return
	}
	reset := limit.Reset
	if reset.IsZero() {
		reset = now.Add(evalLimitWait)
	}
	fmt.Fprintf(w, "\n%s\n", pipeline.LimitLine(reset))
}

// preparedEval holds the validated case and backend resolved once before
// attempts run.
type preparedEval struct {
	src       string
	pluginDir string
	c         evalCase
	sk        evalSkill
	pinned    string
	model     string
	be        agent.Backend
	grader    agent.Backend
	sys       string
}

func prepareEval(src, pluginDir string, rig evalRig) (*preparedEval, error) {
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
		grader:    rig.grader,
		sys:       sys,
	}, nil
}

// attempt runs one replay in a fresh copy of the case directory so files from
// an earlier attempt cannot leak into a retry. It returns why the attempt
// failed (no structured result, wrong decision, or grader FAIL), or "" on
// pass, or the usage limit the replay or the grader hit. Infrastructure
// errors fail t immediately.
func (p *preparedEval) attempt(t *testing.T) (string, *agentrun.LimitError) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(p.src)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "case.json")); err != nil { // the answer key is not for the agent
		t.Fatal(err)
	}
	tools := []string{"Read", "Grep", "Glob"}
	spec := agent.Spec{
		Dir: dir, Model: p.model, Skill: p.c.Skill, Prompt: p.sk.mode + filepath.Join(dir, "brief.md"),
		JSONSchema: p.sk.schema, MaxTurns: evalMaxTurns, AddDirs: []string{p.pluginDir}, PluginDir: p.pluginDir,
		Confined: true, Tools: tools, AllowedTools: tools, SystemPrompt: p.sys,
		LogPath: filepath.Join(t.TempDir(), "run.log"),
	}
	run, err := p.be.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	t.Logf("%s: %s, $%.2f", p.c.Source, p.pinned, res.Usage.CostUSD)
	if limit, ok := errors.AsType[*agentrun.LimitError](res.Err); ok {
		return "", limit
	}
	if res.Structured == nil {
		return fmt.Sprintf("no result (exit %d): %.500s", res.ExitCode, res.Text), nil
	}
	var got map[string]any
	if err := json.Unmarshal(res.Structured, &got); err != nil {
		t.Fatal(err)
	}
	if d, _ := got[p.sk.decision].(string); p.sk.decision != "" && !slices.Contains(p.c.Want, d) {
		return fmt.Sprintf("%s %q, want one of %q\n%s", p.sk.decision, d, p.c.Want, res.Structured), nil
	}
	graded := res.Structured
	if p.c.Grade != "" {
		if graded, err = json.Marshal(got[p.c.Grade]); err != nil {
			t.Fatal(err)
		}
	}
	verdict, err := p.grader.Ask(context.Background(), dir, evalGrader, gradePrompt(p.c.Rubric, graded), "")
	if limit, ok := errors.AsType[*agentrun.LimitError](err); ok {
		return "", limit
	}
	if err != nil {
		t.Fatal(err)
	}
	if !readGrade(verdict) {
		return fmt.Sprintf("the grader failed it: %s\n%s", verdict, res.Structured), nil
	}
	return "", nil
}

// runEval replays a case up to evalMaxAttempts times and returns "" on pass or
// every attempt's failure reason when all attempts fail. A usage limit, hit
// by this case or another before it starts, fails it at once and is recorded
// in rig.stop. Setup errors fail t immediately without retrying.
func runEval(t *testing.T, src, pluginDir string, rig evalRig) string {
	t.Helper()
	p, err := prepareEval(src, pluginDir, rig)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for range evalMaxAttempts {
		if limit := rig.stop.stopped(); limit != nil {
			return "not run: another case hit the " + limit.Error()
		}
		reason, limit := p.attempt(t)
		if limit != nil {
			rig.stop.hit(limit)
			return "stopped, not retried: " + limit.Error()
		}
		if reason == "" {
			for i, r := range reasons {
				t.Logf("attempt %d failed (passed on retry): %s", i+1, r)
			}
			return ""
		}
		reasons = append(reasons, reason)
	}
	var b strings.Builder
	for i, r := range reasons {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "attempt %d: %s", i+1, r)
	}
	return b.String()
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
	if fail := runEval(t, filepath.Join("testdata", "eval", "reviewer-decides-how"), t.TempDir(), evalRig{
		models:   map[string]string{"review-pr": "agy:gemini-4-neon-xhigh"},
		backends: map[string]agent.Backend{"claude": &fakeBackend{}, "agy": replay},
		grader:   grader,
		stop:     &evalStop{},
	}); fail != "" {
		t.Fatal(fail)
	}
	if len(replay.specs) != 1 || replay.specs[0].Model != "gemini-4-neon-xhigh" || replay.specs[0].Skill != "review-pr" {
		t.Errorf("agy backend started %+v, want one review-pr run of gemini-4-neon-xhigh", replay.specs)
	}
	if !slices.Equal(grader.models, []string{evalGrader}) {
		t.Errorf("graded with %q, want %q", grader.models, evalGrader)
	}
}

func TestEvalRetry(t *testing.T) {
	pass := agentrun.Result{Structured: []byte(`{"verdict":"changes"}`)}
	wrong := agentrun.Result{Structured: []byte(`{"verdict":"merge"}`)}
	noRes := agentrun.Result{ExitCode: 1, Text: "empty output"}
	for _, tt := range []struct {
		name         string
		results      []agentrun.Result
		grades       []string
		wantPass     bool
		wantAttempts int
		wantGrades   int
		wantSubstrs  []string
	}{
		{
			name:         "pass first",
			results:      []agentrun.Result{pass},
			grades:       []string{"PASS"},
			wantPass:     true,
			wantAttempts: 1,
			wantGrades:   1,
		},
		{
			name:         "no result then pass",
			results:      []agentrun.Result{noRes, pass},
			grades:       []string{"PASS"},
			wantPass:     true,
			wantAttempts: 2,
			wantGrades:   1,
		},
		{
			name:         "wrong decision then pass",
			results:      []agentrun.Result{wrong, pass},
			grades:       []string{"PASS"},
			wantPass:     true,
			wantAttempts: 2,
			wantGrades:   1,
		},
		{
			name:         "grader fail then pass",
			results:      []agentrun.Result{pass, pass},
			grades:       []string{"Missed rubric.\nFAIL", "Good.\nPASS"},
			wantPass:     true,
			wantAttempts: 2,
			wantGrades:   2,
		},
		{
			name:         "fail twice",
			results:      []agentrun.Result{wrong, pass},
			grades:       []string{"Still wrong.\nFAIL"},
			wantPass:     false,
			wantAttempts: 2,
			wantGrades:   1,
			wantSubstrs:  []string{"attempt 1:", `verdict "merge"`, "attempt 2:", "Still wrong."},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attempt := 0
			replay := &fakeBackend{script: func(agent.Spec) script {
				i := attempt
				attempt++
				return func(_ context.Context, s agent.Spec, _ <-chan struct{}) agentrun.Result {
					// Write a marker on attempt 1 and verify attempt 2 starts
					// from a fresh copy of the case directory.
					marker := filepath.Join(s.Dir, "leaked.txt")
					if i == 0 {
						if err := os.WriteFile(marker, []byte("from attempt 1"), 0o644); err != nil {
							t.Errorf("write marker: %v", err)
						}
					} else if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("attempt %d saw leaked file from attempt 1 (err=%v)", i+1, err)
					}
					if i >= len(tt.results) {
						t.Errorf("unexpected attempt %d", i+1)
						return agentrun.Result{}
					}
					return tt.results[i]
				}
			}}
			grader := &gradeStub{replies: slices.Clone(tt.grades)}
			fail := runEval(t, filepath.Join("testdata", "eval", "reviewer-decides-how"), t.TempDir(), evalRig{
				models:   map[string]string{"review-pr": "claude:sonnet"},
				backends: map[string]agent.Backend{"claude": replay},
				grader:   grader,
				stop:     &evalStop{},
			})
			if tt.wantPass && fail != "" {
				t.Errorf("runEval failed, want pass: %s", fail)
			}
			if !tt.wantPass && fail == "" {
				t.Errorf("runEval passed, want failure")
			}
			for _, sub := range tt.wantSubstrs {
				if !strings.Contains(fail, sub) {
					t.Errorf("failure %q missing %q", fail, sub)
				}
			}
			if len(replay.specs) != tt.wantAttempts {
				t.Errorf("got %d attempts, want %d", len(replay.specs), tt.wantAttempts)
			}
			if len(grader.models) != tt.wantGrades {
				t.Errorf("got %d grader calls, want %d", len(grader.models), tt.wantGrades)
			}
			if len(replay.specs) == 2 && replay.specs[0].Dir == replay.specs[1].Dir {
				t.Errorf("both attempts shared directory %q", replay.specs[0].Dir)
			}
		})
	}
}

// A usage limit from a replay or from the grader stops the case without a
// retry, and the cases after it without starting them; the run prints the
// limit line once, at the latest reset.
func TestEvalLimit(t *testing.T) {
	reset := time.Date(2026, 12, 9, 18, 30, 0, 0, time.UTC)
	limit := &agentrun.LimitError{Line: "Claude AI usage limit reached|1765305000", Reset: reset}
	pass := agentrun.Result{Structured: []byte(`{"verdict":"changes"}`)}
	for _, c := range []struct {
		name      string
		replay    agentrun.Result
		graderErr error
		wantGrade int
	}{
		{"replay", agentrun.Result{ExitCode: 1, IsError: true, Err: limit}, nil, 0},
		{"grader", pass, fmt.Errorf("claude helper: %w", limit), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			replay := &fakeBackend{script: func(agent.Spec) script {
				return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result { return c.replay }
			}}
			grader := &gradeStub{err: c.graderErr}
			rig := evalRig{
				models:   map[string]string{"review-pr": "claude:sonnet"},
				backends: map[string]agent.Backend{"claude": replay},
				grader:   grader,
				stop:     &evalStop{},
			}
			src := filepath.Join("testdata", "eval", "reviewer-decides-how")
			fail := runEval(t, src, t.TempDir(), rig)
			if !strings.Contains(fail, "usage limit") {
				t.Errorf("failure %q does not name the usage limit", fail)
			}
			if len(replay.specs) != 1 || len(grader.models) != c.wantGrade {
				t.Errorf("%d replays and %d grades, want 1 and %d: a limit is not retried", len(replay.specs), len(grader.models), c.wantGrade)
			}
			if fail := runEval(t, src, t.TempDir(), rig); fail == "" || len(replay.specs) != 1 {
				t.Errorf("the next case ran after the limit (%d replays): %q", len(replay.specs), fail)
			}
			var out strings.Builder
			rig.stop.report(&out, reset.Add(-time.Hour))
			if got := strings.TrimSpace(out.String()); got != pipeline.LimitLine(reset) {
				t.Errorf("printed %q, want only %q", out.String(), pipeline.LimitLine(reset))
			}
		})
	}
	t.Run("no reset given", func(t *testing.T) {
		now := reset.Add(-3 * time.Hour)
		s := &evalStop{}
		s.hit(&agentrun.LimitError{Line: "rate limit"})
		var out strings.Builder
		s.report(&out, now)
		if got, want := strings.TrimSpace(out.String()), pipeline.LimitLine(now.Add(evalLimitWait)); got != want {
			t.Errorf("printed %q, want %q", got, want)
		}
	})
	t.Run("latest reset", func(t *testing.T) {
		s := &evalStop{}
		s.hit(limit)
		s.hit(&agentrun.LimitError{Reset: reset.Add(time.Hour)})
		s.hit(&agentrun.LimitError{Reset: reset.Add(-time.Hour)})
		var out strings.Builder
		s.report(&out, reset)
		if got, want := strings.TrimSpace(out.String()), pipeline.LimitLine(reset.Add(time.Hour)); got != want {
			t.Errorf("printed %q, want %q", got, want)
		}
	})
	t.Run("no limit", func(t *testing.T) {
		var out strings.Builder
		(&evalStop{}).report(&out, reset)
		if out.Len() != 0 {
			t.Errorf("printed %q with no limit", out.String())
		}
	})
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
		rig  evalRig
	}{
		{
			name: "missing case.json",
			src:  t.TempDir(),
			rig:  evalRig{models: map[string]string{"review-pr": "claude:sonnet"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
		},
		{
			name: "bad json",
			src:  badJSON,
			rig:  evalRig{models: map[string]string{"review-pr": "claude:sonnet"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
		},
		{
			name: "missing rubric",
			src:  missingRubric,
			rig:  evalRig{models: map[string]string{"review-pr": "claude:sonnet"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
		},
		{
			name: "missing backend",
			src:  validCase,
			rig:  evalRig{models: map[string]string{"review-pr": "agy:model"}, backends: map[string]agent.Backend{"claude": &fakeBackend{}}},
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
// replies is empty; err, when set, instead of a reply.
type gradeStub struct {
	fakeBackend
	models  []string
	replies []string
	err     error
}

func (g *gradeStub) Ask(_ context.Context, _, model, _, _ string) (string, error) {
	g.models = append(g.models, model)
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
