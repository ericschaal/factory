package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

func TestAgyUsageByModel(t *testing.T) {
	const log = `{"event":"init","init":{"model":"first"}}
{"step_update":{"conversation_id":"a","step_index":1,"usage":{"input_tokens":1}}}
{"step_update":{"conversation_id":"a","step_index":1,"usage":{"input_tokens":3,"cache_read_tokens":5}}}
{"event":"init","init":{"model":"next"}}
{"step_update":{"conversation_id":"b","step_index":1,"usage":{"output_tokens":7,"thinking_tokens":6}}}`
	var r agentrun.Result
	parseAgyLog(strings.NewReader(log), &r)
	if r.Usage.Tokens() != 15 || r.ByModel["first"].Input != 3 || r.ByModel["next"].Output != 7 {
		t.Fatal(r.ByModel)
	}
}

func TestAgyArgs(t *testing.T) {
	a := &Agy{}
	s := Spec{Dir: "/w/wt", Model: "gemini-4-neon-low", AddDirs: []string{"/w/repo", "/w/wts"}, JSONSchema: `{"type":"object"}`}
	cases := []struct {
		name   string
		resume bool
		want   []string
	}{
		{"new", false, []string{"--output-format", "stream-json", "--model", "gemini-4-neon-low", "--add-dir", "/w/wt",
			"--settings", `{"toolPermission":"always-proceed"}`, "--json-schema", `{"type":"object"}`, "-p=-go"}},
		{"resume", true, []string{"--output-format", "stream-json", "--model", "gemini-4-neon-low", "--add-dir", "/w/wt",
			"--settings", `{"toolPermission":"always-proceed"}`, "--conversation", "c1", "--json-schema", `{"type":"object"}`, "-p=-go"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := s
			s.Resume, s.SessionID, s.Confined = c.resume, "c1", true
			if got := a.Args(s, "-go", alwaysProceed); !slices.Equal(got, c.want) {
				t.Fatalf("Args =\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func TestAgyReviewUsesThePinnedEffort(t *testing.T) {
	t.Parallel()
	s := Spec{Model: "gemini-4-neon", Effort: "high", Review: "abc", Container: testContainer(), JSONSchema: "{}"}
	args := strings.Join(agyCmd(s, "judge"), " ")
	if strings.Count(args, "--effort high") != 2 || strings.Count(args, "--json-schema") != 1 {
		t.Fatal("review and verdict should share the effort, only the verdict takes the schema")
	}
	s.Resume, s.SessionID = true, "c1"
	args = strings.Join(agyCmd(s, "repair"), " ")
	if strings.Count(args, "--effort high") != 1 || !strings.Contains(args, "--conversation c1") {
		t.Fatal("repair should resume the verdict at its pinned effort")
	}
}

func TestAgyPrompt(t *testing.T) {
	plugin := t.TempDir()
	dir := filepath.Join(plugin, "skills", "review-pr")
	writeFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: review-pr\n---\n\n# review-pr\n\nReview it.\n")
	cases := []struct {
		name string
		s    Spec
		want string
	}{
		{"plain", Spec{Prompt: "say hi"}, "say hi"},
		{"skill", Spec{PluginDir: plugin, Skill: "review-pr", Prompt: "/runs/brief.md"},
			"Base directory for this skill: " + dir + "\n\n# review-pr\n\nReview it.\n\nARGUMENTS: /runs/brief.md"},
		{"skill without arguments", Spec{PluginDir: plugin, Skill: "review-pr"},
			"Base directory for this skill: " + dir + "\n\n# review-pr\n\nReview it."},
		{"system prompt", Spec{Prompt: "go", SystemPrompt: "Be brief."}, "Be brief.\n\ngo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := agyPrompt(c.s)
			if err != nil || got != c.want {
				t.Fatalf("agyPrompt = %q, %v\nwant %q", got, err, c.want)
			}
		})
	}
	if _, err := agyPrompt(Spec{PluginDir: plugin, Skill: "missing"}); err == nil {
		t.Fatal("no error for a missing skill")
	}
}

// TestAgyPromptOtherSkills: an agy run is told about every other skill in
// the plugin, since agy cannot load the plugin and see them itself.
func TestAgyPromptOtherSkills(t *testing.T) {
	plugin := t.TempDir()
	write := func(skill, md string) string {
		t.Helper()
		dir := filepath.Join(plugin, "skills", skill)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "SKILL.md")
		if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("review-pr", "---\nname: review-pr\ndescription: Review a PR.\n---\n\nReview it.\n")
	creator := write("skill-creator", "---\nname: skill-creator\ndescription: Create new skills.\n---\n\nCreate.\n")
	folded := write("folded-skill", "---\nname: folded-skill\ndescription: >\n  Quality review\n  of a change.\n---\n\nLook.\n")
	if err := os.MkdirAll(filepath.Join(plugin, "skills", "no-skill-md"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := agyPrompt(Spec{PluginDir: plugin, Skill: "review-pr", Prompt: "/b.md"})
	if err != nil {
		t.Fatal(err)
	}
	want := "Base directory for this skill: " + filepath.Join(plugin, "skills", "review-pr") + "\n\nReview it.\n\n" +
		"Other skills you can use: when one fits, read its SKILL.md and follow it.\n" +
		"- folded-skill (" + folded + "): Quality review of a change.\n" +
		"- skill-creator (" + creator + "): Create new skills.\n\n" +
		"ARGUMENTS: /b.md"
	if got != want {
		t.Fatalf("agyPrompt =\n%s\nwant\n%s", got, want)
	}
}

func TestParseAgyLog(t *testing.T) {
	cases := []struct {
		file    string
		session string
		text    string
		typed   string
		isError bool
		resume  bool
	}{
		{"typed.jsonl", "918c3351-21ca-4312-b301-68774b5b367c", "{\"pwd\":\"/tmp/agyprobe.CYe2\"}\n", `{"pwd":"/tmp/agyprobe.CYe2"}`, false, false},
		{"resumed.jsonl", "918c3351-21ca-4312-b301-68774b5b367c", "{\"pwd\":\"/tmp/agyprobe.CYe2\"}\n", `{"pwd":"/tmp/agyprobe.CYe2"}`, false, false},
		{"resumed-run.jsonl", "918c3351-21ca-4312-b301-68774b5b367c", "{\"pwd\":\"/tmp/agyprobe.CYe2\"}\n", `{"pwd":"/tmp/agyprobe.CYe2"}`, false, false},
		{"not-found.jsonl", "00000000-1111-2222-3333-444444444444", `conversation "00000000-1111-2222-3333-444444444444" not found`, "", true, true},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", "agy", c.file))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var r agentrun.Result
			parseAgyLog(f, &r)
			if r.SessionID != c.session || r.Text != c.text || string(r.Structured) != c.typed ||
				r.IsError != c.isError || errors.Is(r.Err, agentrun.ErrSessionNotFound) != c.resume || (limitOf(r) != nil) {
				t.Fatalf("parseAgyLog = %+v (structured %s)", r, r.Structured)
			}
			if c.file != "not-found.jsonl" && r.Model != "gemini-4-neon-low" {
				t.Fatalf("model %q", r.Model)
			}
		})
	}
}

// Usage sums the log's steps: each turn once, though agy's result lines add
// up the whole conversation. Output is output_tokens, which holds thinking.
func TestParseAgyLogUsage(t *testing.T) {
	cases := []struct {
		file string
		want agentrun.Usage
	}{
		// A fresh run: its last result line's usage.
		{"typed.jsonl", agentrun.Usage{Input: 14737, Output: 635, CacheRead: 10548, NoPrice: true}},
		// A repair turn appended to the run's own log: both turns, once each,
		// which is the last result line's usage.
		{"resumed.jsonl", agentrun.Usage{Input: 30571, Output: 720, CacheRead: 10548, NoPrice: true}},
		// A run that resumed an earlier run's conversation in its own log:
		// its turn only, not the result line's 30571 input tokens.
		{"resumed-run.jsonl", agentrun.Usage{Input: 30571 - 14737, Output: 720 - 635, CacheRead: 0, NoPrice: true}},
		// No tokens: no usage at all.
		{"not-found.jsonl", agentrun.Usage{}},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", "agy", c.file))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var r agentrun.Result
			parseAgyLog(f, &r)
			if r.Usage != c.want {
				t.Fatalf("usage = %+v, want %+v", r.Usage, c.want)
			}
		})
	}
}

// A resumed turn that dies before its result does not keep the last turn's.
func TestParseAgyLogDeadResume(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "agy", "typed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	init, _, _ := strings.Cut(string(b), "\n")
	var r agentrun.Result
	parseAgyLog(strings.NewReader(string(b)+init+"\n"), &r)
	if r.Structured != nil || r.Text != "" {
		t.Fatalf("kept the earlier turn's result: %+v", r)
	}
}

func TestAgyQuota(t *testing.T) {
	reset := time.Date(2026, 12, 3, 14, 27, 51, 0, time.UTC)
	cases := []struct {
		name, file, model string
		limit             bool
		reset             time.Time
	}{
		{"quota left", "usage.json", "gemini-4-neon-low", false, time.Time{}},
		{"neon used up", "usage-exhausted.json", "gemini-4-neon-xhigh", true, reset},
		{"another group's model", "usage-exhausted.json", "claude-opus-5-5-high", false, time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "agy", c.file))
			if err != nil {
				t.Fatal(err)
			}
			err = agyQuota(raw, c.model)
			limit, limited := errors.AsType[*agentrun.LimitError](err)
			if (err != nil) != c.limit || limited != c.limit {
				t.Fatalf("agyQuota = %v, want a limit %v", err, c.limit)
			}
			if limit != nil && (!limit.Reset.Equal(c.reset) || limit.Line == "" || len(limit.Quotas) != 1 || limit.Quotas[0].Name != "Gemini Models" || !agentrun.InQuota(c.model, limit.Quotas[0].Models)) {
				t.Fatalf("agyQuota = %+v, want reset %v with a line and the Gemini Models quota", limit, c.reset)
			}
		})
	}
	// A remaining share written as 0 is used up too.
	zero := `{"command":{"data":{"groups":[{"name":"G","description":"Models within this group: Gemini 4 Neon","buckets":[{"name":"5h","remaining_fraction":0,"reset_time":"2026-12-03T14:27:51Z"}]}]}}}`
	if limit, ok := errors.AsType[*agentrun.LimitError](agyQuota([]byte(zero), "gemini-4-neon-low")); !ok || !limit.Reset.Equal(reset) || !reflect.DeepEqual(limit.Quotas, []agentrun.Quota{{Name: "G", Models: []string{"gemini-4-neon"}}}) {
		t.Fatalf("agyQuota = %+v", limit)
	}
	// An unknown reset time stays unknown.
	raw := `{"command":{"data":{"groups":[{"name":"G","description":"Models within this group: Gemini 4 Neon","buckets":[{"name":"Weekly","reset_time":"1970-01-01T00:00:00Z"}]}]}}}`
	if limit, ok := errors.AsType[*agentrun.LimitError](agyQuota([]byte(raw), "gemini-4-neon-low")); !ok || !limit.Reset.IsZero() {
		t.Fatalf("agyQuota = %+v", limit)
	}
}

func TestAgyQuotaInconclusive(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"{", `{"status":"ERROR"}`, `{}`,
		`{"command":{"data":{"groups":[{"description":"Models: Other","buckets":[{"remaining_fraction":1}]}]}}}`,
		`{"command":{"data":{"groups":[{"description":"Models: Gemini 4 Neon","buckets":[]}]}}}`,
	} {
		err := agyQuota([]byte(raw), "gemini-4-neon-low")
		if _, limited := errors.AsType[*agentrun.LimitError](err); err == nil || limited {
			t.Errorf("agyQuota(%q) = %v, want an inconclusive reading", raw, err)
		}
	}
}

// fakeAgy writes an agy that prints its environment's policy and binary on
// stderr and then a result: a typed one, or with FAKE_AGY=fail an error
// and exit 1. agy usage --json prints the used-up fixture.
func fakeAgy(t *testing.T) string {
	t.Helper()
	usage, err := filepath.Abs(filepath.Join("testdata", "agy", "usage-exhausted.json"))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "agy")
	script := `#!/bin/sh
if [ "$1" = usage ]; then cat '` + usage + `'; exit 0; fi
echo "$FACTORY_POLICY $FACTORY_BIN" >&2
echo '{"event":"init","conversation_id":"c9","init":{"model":"gemini-4-neon-low"}}'
if [ "$FAKE_AGY" = fail ]; then
  echo '{"event":"result","result":{"conversation_id":"c9","status":"ERROR","error":"the model stopped"}}'
  exit 1
fi
echo '{"event":"result","result":{"conversation_id":"c9","status":"SUCCESS","response":"ok","structured_output":{"a":1}}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// Start writes a confined run's policy and installs the hook; the run's
// environment names both to the hook.
func TestAgyStart(t *testing.T) {
	dir := t.TempDir()
	a := &Agy{Bin: fakeAgy(t), Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
	s := Spec{Dir: dir, Model: "gemini-4-neon-low", Prompt: "go", SessionID: "ignored", Confined: true, Tools: []string{"Read"}, AllowedTools: []string{"Read"},
		DisallowedTools: []string{"Bash(git push:*)"}, LogPath: filepath.Join(dir, "runs", "r1.log"), PIDPath: filepath.Join(dir, "r1.pid")}
	run, err := a.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	if res.SessionID != "c9" || string(res.Structured) != `{"a":1}` || res.IsError || (limitOf(res) != nil) {
		t.Fatalf("result %+v", res)
	}
	policy := filepath.Join(dir, "runs", "r1.policy.json")
	log, _ := os.ReadFile(s.LogPath)
	if !strings.Contains(string(log), policy+" /bin/factory") {
		t.Fatalf("the run's environment does not name the policy and binary:\n%s", log)
	}
	p, err := LoadPolicy(policy)
	if err != nil {
		t.Fatal(err)
	}
	want := Policy{Dir: dir, Tools: []string{"Read"}, Allow: []string{"Read"}, Deny: []string{"Bash(git push:*)"}, Protect: []string{policy, a.HooksFile}}
	pj, _ := json.Marshal(p)
	wj, _ := json.Marshal(want)
	if string(pj) != string(wj) {
		t.Fatalf("policy %s, want %s", pj, wj)
	}
	if b, err := os.ReadFile(a.HooksFile); err != nil || !strings.Contains(string(b), "hook pretool") {
		t.Fatalf("hook not installed: %s %v", b, err)
	}
}

// A hook removed from agy's hooks file while the dispatcher runs is back
// before the next run starts.
func TestAgyStartReinstallsHook(t *testing.T) {
	dir := t.TempDir()
	a := &Agy{Bin: fakeAgy(t), Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
	start := func(name string) {
		t.Helper()
		run, err := a.Start(t.Context(), Spec{Dir: dir, Model: "gemini-4-neon-low", Prompt: "go", Confined: true, LogPath: filepath.Join(dir, name+".log")})
		if err != nil {
			t.Fatal(err)
		}
		run.Wait()
	}
	start("r1")
	writeFile(t, a.HooksFile, `{"lint":{"PostToolUse":[]}}`)
	start("r2")
	b, err := os.ReadFile(a.HooksFile)
	if err != nil || !strings.Contains(string(b), "hook pretool") || !strings.Contains(string(b), "lint") {
		t.Fatalf("hooks file after the second start: %s %v", b, err)
	}
}

// A failed run reads agy usage: a used-up quota of its model's group is a
// limit, until the quota resets.
func TestAgyFailedRunReadsUsage(t *testing.T) {
	dir := t.TempDir()
	a := &Agy{Bin: fakeAgy(t), Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
	s := Spec{Dir: dir, Model: "gemini-4-neon-low", Prompt: "go", Confined: true, Env: []string{"FAKE_AGY=fail"}, LogPath: filepath.Join(dir, "r2.log")}
	run, err := a.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	if res.ExitCode != 1 || !res.IsError || limitOf(res) == nil || !resetOf(res).Equal(time.Date(2026, 12, 3, 14, 27, 51, 0, time.UTC)) {
		t.Fatalf("result %+v", res)
	}
}

// Parse reads only the log: it runs no agy command, so reading a run left by
// a restart never waits on agy usage. The fake agy records any call.
func TestAgyParseRunsNoCommand(t *testing.T) {
	dir := t.TempDir()
	called := filepath.Join(dir, "called")
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> '"+called+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "r.log")
	failed := `{"event":"init","conversation_id":"c9","init":{"model":"gemini-4-neon-low"}}
{"event":"result","result":{"conversation_id":"c9","status":"ERROR","error":"the model stopped"}}
`
	if err := os.WriteFile(log, []byte(failed), 0o644); err != nil {
		t.Fatal(err)
	}
	got := (&Agy{Bin: bin}).Parse(log, time.Now())
	if got.SessionID != "c9" || !got.IsError || got.Text != "the model stopped" {
		t.Fatalf("Parse = %+v", got)
	}
	if b, err := os.ReadFile(called); err == nil {
		t.Fatalf("Parse ran agy: %s", b)
	}
}

func TestAgyAsk(t *testing.T) {
	dir := t.TempDir()
	a := &Agy{Bin: fakeAgy(t), Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
	if got, err := a.Ask(t.Context(), Query{Dir: dir, Model: "gemini-4-neon-low", Prompt: "hi"}); err != nil || got != "ok" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	if got, err := a.Ask(t.Context(), Query{Dir: dir, Model: "gemini-4-neon-low", Prompt: "hi", JSONSchema: `{"type":"object"}`}); err != nil || got != `{"a":1}` {
		t.Fatalf("Ask with a schema = %q, %v", got, err)
	}
	t.Setenv("FAKE_AGY", "fail")
	got, err := a.Ask(t.Context(), Query{Dir: dir, Model: "gemini-4-neon-low", Prompt: "hi"})
	if _, exited := errors.AsType[*exec.ExitError](err); !exited || !strings.Contains(err.Error(), "the model stopped") {
		t.Fatalf("Ask = %q, %v", got, err)
	}
}

// Ask's error says what failed: the result's text when agy exits 0 with an
// ERROR result, and the command's own error, still visible to errors.Is,
// when the command fails.
func TestAgyAskError(t *testing.T) {
	ctx := t.Context()
	cases := []struct {
		name   string
		script string
		check  func(t *testing.T, err error)
	}{
		{
			name: "error result, exit 0",
			script: `echo '{"event":"result","result":{"conversation_id":"c9","status":"ERROR","error":"boom"}}'
`,
			check: func(t *testing.T, err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "<nil>") {
					t.Fatalf("Ask error = %v", err)
				}
			},
		},
		{
			name: "timed out",
			script: `exec sleep 30
`,
			check: func(t *testing.T, err error) {
				t.Helper()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Ask error = %v, want one wrapping context.DeadlineExceeded", err)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "agy")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+c.script), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			a := &Agy{Bin: bin, Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
			_, err := a.Ask(ctx, Query{Dir: dir, Model: "gemini-4-neon-low", Prompt: "hi"})
			c.check(t, err)
		})
	}
}

// The factory starts agy only headless, so factory plan cannot run on it.
func TestAgyHasNoInteractiveSession(t *testing.T) {
	if _, err := (&Agy{}).Interactive(Spec{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Interactive = %v, want errors.ErrUnsupported", err)
	}
}

// A run that is neither confined nor in a container starts nowhere, on any
// backend: nothing on the host would hold it.
func TestStartRefusesUncontained(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch \"$0.ran\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, be := range map[string]Backend{"claude": &Claude{Bin: bin}, "agy": &Agy{Bin: bin, HooksFile: filepath.Join(dir, "hooks.json")}} {
		t.Run(name, func(t *testing.T) {
			_, err := be.Start(t.Context(), Spec{Dir: dir, Model: "m", Prompt: "go", LogPath: filepath.Join(dir, name+".log")})
			if !errors.Is(err, errUncontained) {
				t.Errorf("Start = %v, want errUncontained", err)
			}
		})
	}
	if _, err := (&Claude{Bin: bin}).Interactive(Spec{Dir: dir, Model: "m", Confined: true}); !errors.Is(err, errUncontained) {
		t.Errorf("Interactive with no sandbox = %v, want errUncontained", err)
	}
	if _, err := os.Stat(bin + ".ran"); err == nil {
		t.Error("the agent ran")
	}
	if _, err := os.Stat(filepath.Join(dir, "hooks.json")); err == nil {
		t.Error("the hook was installed for a run that never started")
	}
}
