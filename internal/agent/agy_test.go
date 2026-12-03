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
		{"a model no group names", "usage-exhausted.json", "gemini-9", true, reset},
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
	// An unknown reset time stays unknown.
	raw := `{"command":{"data":{"groups":[{"name":"G","description":"Models within this group: Gemini 4 Neon","buckets":[{"name":"Weekly","reset_time":"1970-01-01T00:00:00Z"}]}]}}}`
	if limit, at, _ := UsageLimit([]byte(raw), "gemini-4-neon-low"); !limit || !at.IsZero() {
		t.Fatalf("UsageLimit = %v, %v", limit, at)
	}
}

// Start writes the run's policy and installs the hook; the run's environment
// names both to the hook.
func TestAgyStart(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	// A fake agy that prints its environment's policy and a result line.
	os.WriteFile(bin, []byte("#!/bin/sh\necho \"$FACTORY_POLICY $FACTORY_BIN\" >&2\n"+
		`echo '{"event":"init","conversation_id":"c9","init":{"model":"m"}}'`+"\n"+
		`echo '{"event":"result","result":{"conversation_id":"c9","status":"SUCCESS","response":"ok","structured_output":{"a":1}}}'`+"\n"), 0o755)
	a := &Agy{Bin: bin, Factory: "/bin/factory", HooksFile: filepath.Join(dir, "hooks.json")}
	s := Spec{Dir: dir, Model: "m", Prompt: "go", SessionID: "ignored", AllowedTools: []string{"Read"},
		DisallowedTools: []string{"Bash(git push:*)"}, LogPath: filepath.Join(dir, "runs", "r1.log"), PIDPath: filepath.Join(dir, "r1.pid")}
	run, err := a.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	if res.SessionID != "c9" || string(res.Structured) != `{"a":1}` || res.IsError {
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
