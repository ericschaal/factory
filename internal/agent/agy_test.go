package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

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
			s.Resume, s.SessionID = c.resume, "c1"
			if got := a.Args(s, "-go"); !slices.Equal(got, c.want) {
				t.Fatalf("Args =\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func TestAgyPrompt(t *testing.T) {
	plugin := t.TempDir()
	dir := filepath.Join(plugin, "skills", "review-pr")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: review-pr\n---\n\n# review-pr\n\nReview it.\n"), 0o644)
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
	folded := write("ponytail-review", "---\nname: ponytail-review\ndescription: >\n  Quality review\n  of a change.\n---\n\nLook.\n")
	os.MkdirAll(filepath.Join(plugin, "skills", "no-skill-md"), 0o755)

	got, err := agyPrompt(Spec{PluginDir: plugin, Skill: "review-pr", Prompt: "/b.md"})
	if err != nil {
		t.Fatal(err)
	}
	want := "Base directory for this skill: " + filepath.Join(plugin, "skills", "review-pr") + "\n\nReview it.\n\n" +
		"Other skills you can use: when one fits, read its SKILL.md and follow it.\n" +
		"- ponytail-review (" + folded + "): Quality review of a change.\n" +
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
		{"not-found.jsonl", "00000000-1111-2222-3333-444444444444", `conversation "00000000-1111-2222-3333-444444444444" not found`, "", true, true},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", "agy", c.file))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var r Result
			ParseAgyLog(f, &r, time.Now())
			if r.SessionID != c.session || r.Text != c.text || string(r.Structured) != c.typed ||
				r.IsError != c.isError || r.ResumeFailed != c.resume || r.Limit {
				t.Fatalf("ParseAgyLog = %+v (structured %s)", r, r.Structured)
			}
			if c.file != "not-found.jsonl" && r.Model != "gemini-4-neon-low" {
				t.Fatalf("model %q", r.Model)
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
	var r Result
	ParseAgyLog(strings.NewReader(string(b)+init+"\n"), &r, time.Now())
	if r.Structured != nil || r.Text != "" {
		t.Fatalf("kept the earlier turn's result: %+v", r)
	}
}

func TestUsageLimit(t *testing.T) {
	reset := time.Date(2026, 12, 3, 14, 27, 51, 0, time.UTC)
	cases := []struct {
		name, file, model string
		limit             bool
		reset             time.Time
	}{
		{"quota left", "usage.json", "gemini-4-neon-low", false, time.Time{}},
		{"neon used up", "usage-exhausted.json", "gemini-4-neon-xhigh", true, reset},
		{"another group's model", "usage-exhausted.json", "claude-opus-5-5-high", false, time.Time{}},
		{"a model no group names", "usage-exhausted.json", "gemini-9", false, time.Time{}},
		{"no model", "usage-exhausted.json", "", false, time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "agy", c.file))
			if err != nil {
				t.Fatal(err)
			}
			limit, at, line := UsageLimit(raw, c.model)
			if limit != c.limit || !at.Equal(c.reset) || limit != (line != "") {
				t.Fatalf("UsageLimit = %v, %v, %q", limit, at, line)
			}
		})
	}
	// A remaining share written as 0 is used up too.
	zero := `{"command":{"data":{"groups":[{"name":"G","description":"Models within this group: Gemini 4 Neon","buckets":[{"name":"5h","remaining_fraction":0,"reset_time":"2026-12-03T14:27:51Z"}]}]}}}`
	if limit, at, _ := UsageLimit([]byte(zero), "gemini-4-neon-low"); !limit || !at.Equal(reset) {
		t.Fatalf("UsageLimit = %v, %v", limit, at)
	}
	// An unknown reset time stays unknown.
	raw := `{"command":{"data":{"groups":[{"name":"G","description":"Models within this group: Gemini 4 Neon","buckets":[{"name":"Weekly","reset_time":"1970-01-01T00:00:00Z"}]}]}}}`
	if limit, at, _ := UsageLimit([]byte(raw), "gemini-4-neon-low"); !limit || !at.IsZero() {
		t.Fatalf("UsageLimit = %v, %v", limit, at)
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

// Start writes the run's policy and installs the hook; the run's environment
// names both to the hook.
func TestAgyStart(t *testing.T) {
	dir := t.TempDir()
	a := &Agy{Bin: fakeAgy(t), Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
	s := Spec{Dir: dir, Model: "gemini-4-neon-low", Prompt: "go", SessionID: "ignored", AllowedTools: []string{"Read"},
		DisallowedTools: []string{"Bash(git push:*)"}, LogPath: filepath.Join(dir, "runs", "r1.log"), PIDPath: filepath.Join(dir, "r1.pid")}
	run, err := a.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	if res.SessionID != "c9" || string(res.Structured) != `{"a":1}` || res.IsError || res.Limit {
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
	want := Policy{Dir: dir, Allow: []string{"Read"}, Deny: []string{"Bash(git push:*)"}, Protect: []string{policy, a.HooksFile}}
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
		run, err := a.Start(t.Context(), Spec{Dir: dir, Model: "gemini-4-neon-low", Prompt: "go", LogPath: filepath.Join(dir, name+".log")})
		if err != nil {
			t.Fatal(err)
		}
		run.Wait()
	}
	start("r1")
	os.WriteFile(a.HooksFile, []byte(`{"lint":{"PostToolUse":[]}}`), 0o644)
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
	s := Spec{Dir: dir, Model: "gemini-4-neon-low", Prompt: "go", Env: []string{"FAKE_AGY=fail"}, LogPath: filepath.Join(dir, "r2.log")}
	run, err := a.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	if res.ExitCode != 1 || !res.IsError || !res.Limit || !res.LimitReset.Equal(time.Date(2026, 12, 3, 14, 27, 51, 0, time.UTC)) {
		t.Fatalf("result %+v", res)
	}
	if got := a.Parse(s.LogPath, time.Now()); !got.Limit || got.SessionID != "c9" {
		t.Fatalf("Parse = %+v", got)
	}
}

func TestAgyAsk(t *testing.T) {
	dir := t.TempDir()
	a := &Agy{Bin: fakeAgy(t), Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
	if got, err := a.Ask(t.Context(), dir, "gemini-4-neon-low", "hi"); err != nil || got != "ok" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	t.Setenv("FAKE_AGY", "fail")
	if got, err := a.Ask(t.Context(), dir, "gemini-4-neon-low", "hi"); err == nil || !strings.Contains(err.Error(), "the model stopped") {
		t.Fatalf("Ask = %q, %v", got, err)
	}
}
