package agent

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/schema"
	"github.com/google/jsonschema-go/jsonschema"
)

func TestCodexArgs(t *testing.T) {
	c := &Codex{}
	s := Spec{Dir: "/w/wt", Model: "gpt-5.5-codex", AddDirs: []string{"/w/repo", "/w/wts"}, Confined: true, SessionID: "t1"}
	head := []string{"exec", "--json", "-m", "gpt-5.5-codex", "--ignore-user-config", "--skip-git-repo-check",
		"-s", "read-only", "-c", `approval_policy="never"`, "-c", `web_search="disabled"`, "-c", "allow_login_shell=false", "--add-dir", "/w/repo", "--add-dir", "/w/wts", "-C", "/w/wt"}
	cases := []struct {
		name   string
		resume bool
		schema string
		want   []string
	}{
		{"new", false, "", slices.Concat(head, []string{"--", "-go"})},
		{"typed", false, "/runs/r1.schema.json", slices.Concat(head, []string{"--output-schema", "/runs/r1.schema.json", "--", "-go"})},
		{"resume", true, "", slices.Concat(head, []string{"resume", "t1", "--", "-go"})},
	}
	for _, c2 := range cases {
		t.Run(c2.name, func(t *testing.T) {
			s := s
			s.Resume = c2.resume
			if got := c.Args(s, "-go", c2.schema); !slices.Equal(got, c2.want) {
				t.Fatalf("Args =\n%q\nwant\n%q", got, c2.want)
			}
		})
	}
}

func TestCodexEffort(t *testing.T) {
	want := []string{"-c", `model_reasoning_effort="high"`}
	s := Spec{Dir: "/w/wt", Model: "gpt-6.2-sol", Effort: "high"}
	for name, args := range map[string][]string{
		"host":      (&Codex{}).Args(s, "go", ""),
		"container": codexCmd(s, "go", ""),
	} {
		t.Run(name, func(t *testing.T) {
			i := slices.Index(args, want[1])
			if i < 1 || args[i-1] != want[0] {
				t.Errorf("want %q in %q", want, args)
			}
		})
	}
	if args := (&Codex{}).Args(Spec{Model: "gpt-6.2-sol"}, "go", ""); slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "model_reasoning_effort") }) {
		t.Errorf("no effort asked, but got %q", args)
	}
}

// fakeCodex writes a codex that prints its environment's policy on stderr,
// checks that its stdin is at its end at once, and replays the
// fixture named by FAKE_CODEX (typed.jsonl by default), exiting 1 for a
// failed one.
func fakeCodex(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "codex")
	script := `#!/bin/sh
echo "env [$FACTORY_POLICY]" >&2
if [ -t 0 ] || [ -n "$(cat)" ]; then echo "stdin is open" >&2; fi
echo "args $*" >&2
f=${FAKE_CODEX:-typed.jsonl}
cat '` + dir + `'/$f
case $f in limit*|not-found*) exit 1;; esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// Start writes a confined run's strict schema next to its log, sets no hook
// and writes no policy, and closes the run's stdin.
func TestCodexStart(t *testing.T) {
	dir := t.TempDir()
	c := &Codex{Bin: fakeCodex(t)}
	s := Spec{Dir: dir, Model: "gpt-5.5-codex", Prompt: "go", SessionID: "ignored", Confined: true, Tools: []string{"Read", "Bash"},
		AllowedTools: []string{"Read", "Bash(git log:*)"}, DisallowedTools: []string{"Bash(git push:*)"},
		JSONSchema: `{"type":"object","properties":{"word":{"type":"string"},"note":{"type":"string"}},"required":["word"]}`,
		LogPath:    filepath.Join(dir, "runs", "r1.log"), PIDPath: filepath.Join(dir, "r1.pid")}
	// The test's own stdin has input: the run must not see it.
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("input"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	stdin := os.Stdin
	os.Stdin = in
	t.Cleanup(func() { os.Stdin = stdin; in.Close() })
	run, err := c.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	if res.SessionID != "01a255a3-7421-7d50-817c-28ace3939554" || string(res.Structured) != `{"word":"smoke"}` || res.IsError || res.Err != nil {
		t.Fatalf("result %+v (structured %s)", res, res.Structured)
	}
	schemaFile := filepath.Join(dir, "runs", "r1.schema.json")
	log, _ := os.ReadFile(s.LogPath)
	if !strings.Contains(string(log), "env []") {
		t.Fatalf("the run's environment names a policy:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(dir, "runs", "r1.policy.json")); !os.IsNotExist(err) {
		t.Fatalf("the run has a policy file: %v", err)
	}
	if strings.Contains(string(log), "stdin is open") {
		t.Fatalf("the run's stdin is open:\n%s", log)
	}
	if !strings.Contains(string(log), "--output-schema "+schemaFile+" -- go") || strings.Contains(string(log), " resume ") {
		t.Fatalf("args:\n%s", log)
	}
	b, err := os.ReadFile(schemaFile)
	if want := `{"additionalProperties":false,"properties":{"note":{"type":["string","null"]},"word":{"type":"string"}},"required":["note","word"],"type":"object"}`; err != nil || string(b) != want {
		t.Fatalf("schema file %s, %v; want %s", b, err, want)
	}
}

// A run that is not confined and has no container is refused, and runs
// nothing.
func TestCodexStartRefusesUncontained(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch \"$0.ran\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Codex{Bin: bin}
	_, err := c.Start(t.Context(), Spec{Dir: dir, Model: "m", Prompt: "go", LogPath: filepath.Join(dir, "a.log")})
	if !errors.Is(err, errUncontained) {
		t.Errorf("Start = %v, want errUncontained", err)
	}
	if _, err := os.Stat(bin + ".ran"); err == nil {
		t.Error("codex ran")
	}
}

// The factory's own notes in a run's log are not Codex's errors.
func TestParseCodexLogSkipsFactoryNotes(t *testing.T) {
	log := `{"type":"thread.started","thread_id":"t1"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}
factory: saving the sign-in codex refreshed: pull rate limit, no rollout found for thread id t0
`
	var r agentrun.Result
	parseCodexLog(strings.NewReader(log), &r, time.Now())
	if r.Err != nil || r.IsError || r.Text != "done" {
		t.Errorf("result %+v", r)
	}
}

func TestParseCodexLog(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 30, 0, 0, time.UTC)
	const thread = "01a255a3-7421-7d50-817c-28ace3939554"
	cases := []struct {
		file     string
		session  string
		text     string
		typed    string
		isError  bool
		notFound bool
		reset    time.Time // when a limit is expected
		usage    agentrun.Usage
	}{
		// The final agent message, its null field dropped.
		{"typed.jsonl", thread, `{"word":"smoke","note":null}`, `{"word":"smoke"}`, false, false, time.Time{},
			agentrun.Usage{Input: 60, CacheRead: 40, Output: 20, NoPrice: true}},
		// A repair turn appended to the run's own log: the last turn's
		// message; the thread's last count, which holds both turns.
		{"resumed.jsonl", thread, `{"word":"again"}`, `{"word":"again"}`, false, false, time.Time{},
			agentrun.Usage{Input: 120, CacheRead: 80, Output: 40, NoPrice: true}},
		// A run that resumed a thread begun in another run's log: only its
		// own turn, the thread's total less the one before the log.
		{"resumed-elsewhere.jsonl", thread, `{"word":"later"}`, `{"word":"later"}`, false, false, time.Time{},
			agentrun.Usage{Input: 40, CacheRead: 10, Output: 10, NoPrice: true}},
		// A message that is not a JSON object is no typed result.
		{"refused.jsonl", "01a255a3-9c8d-72c1-b868-bc25f38840f3", "done", "", false, false, time.Time{},
			agentrun.Usage{Input: 180, CacheRead: 120, Output: 60, NoPrice: true}},
		{"not-found.jsonl", "", "Error: thread/resume: thread/resume failed: no rollout found for thread id 01a255a3-0000-7000-8000-000000000000 (code -32600)",
			"", true, true, time.Time{}, agentrun.Usage{}},
		{"limit.jsonl", "01a255a3-9eab-7ed2-98ab-d0fad780f87e", "", "", true, false, time.Date(2026, 12, 11, 14, 40, 0, 0, time.UTC), agentrun.Usage{}},
		{"limit-clock.jsonl", "01a255a3-9f55-7f72-be7c-0dfbea1f28d9", "", "", true, false, time.Date(2026, 12, 8, 14, 26, 0, 0, time.UTC), agentrun.Usage{}},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			r := (&Codex{}).Parse(filepath.Join("testdata", "codex", c.file), now)
			if r.SessionID != c.session || string(r.Structured) != c.typed || r.IsError != c.isError ||
				errors.Is(r.Err, agentrun.ErrSessionNotFound) != c.notFound || r.Usage != c.usage {
				t.Fatalf("Parse = %+v (structured %s)", r, r.Structured)
			}
			if c.text != "" && r.Text != c.text {
				t.Fatalf("text %q, want %q", r.Text, c.text)
			}
			limit := limitOf(r)
			if (limit != nil) != !c.reset.IsZero() {
				t.Fatalf("limit %+v, want one resetting %v", limit, c.reset)
			}
			if limit != nil && (!limit.Reset.Equal(c.reset) || !strings.Contains(limit.Line, "usage limit") || !strings.Contains(r.Text, "usage limit")) {
				t.Fatalf("limit %+v, want reset %v", limit, c.reset)
			}
		})
	}
}

func TestCodexUsageByModel(t *testing.T) {
	const log = `{"type":"factory.thread_total","thread_id":"a","usage":{"input_tokens":30,"cached_input_tokens":10}}
{"type":"thread.started","thread_id":"a","model":"first"}
{"type":"turn.completed","usage":{"input_tokens":50,"cached_input_tokens":20,"output_tokens":3}}
{"type":"turn.completed","model":"next","usage":{"input_tokens":80,"cached_input_tokens":21,"output_tokens":7}}
{"type":"turn.completed","usage":{"input_tokens":80,"cached_input_tokens":21,"output_tokens":7}}
{"type":"factory.review_usage","thread_id":"b","usage":{"input_tokens":10}}`
	var r agentrun.Result
	parseCodexLog(strings.NewReader(log), &r, time.Now())
	if r.Usage.Tokens() != 67 || r.ByModel["first"].Input != 10 || r.ByModel["next"].CacheRead != 1 ||
		r.ByModel["next"].Output != 4 || r.ByModel[""].Input != 10 {
		t.Fatal(r.ByModel)
	}
}

// A run resuming a thread writes the thread's total from the other runs'
// logs in its own log, before its turns; a thread they lack gets none.
func TestMarkThreadTotal(t *testing.T) {
	const thread = "01a255a3-7421-7d50-817c-28ace3939554"
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", "codex", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	dir := t.TempDir()
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("author.log", read("typed.jsonl"))
	write("other.log", read("refused.jsonl"))
	// An earlier changes run on the thread, whose total is the latest.
	write("changes.log", read("resumed.jsonl"))
	run := filepath.Join(dir, "next.log")
	if err := markThreadTotal(run, thread); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(run, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	turn := `{"type":"thread.started","thread_id":"` + thread + `"}
{"type":"turn.started"}
{"type":"turn.completed","usage":{"input_tokens":250,"cached_input_tokens":100,"cache_write_input_tokens":0,"output_tokens":50}}
`
	if _, err := f.WriteString(turn); err != nil {
		t.Fatal(err)
	}
	f.Close()
	r := (&Codex{}).Parse(run, time.Now())
	if want := (agentrun.Usage{Input: 30, CacheRead: 20, Output: 10, NoPrice: true}); r.Usage != want {
		t.Errorf("usage %+v, want %+v", r.Usage, want)
	}

	fresh := filepath.Join(dir, "fresh.log")
	if err := markThreadTotal(fresh, "01a255a3-0000-7000-8000-000000000000"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Errorf("a thread no other log has: stat %v, want no log", err)
	}
}

// threadTotal reads the other logs newest first and stops at the first with
// a completed turn on the thread, so an older log, even one claiming a larger
// total, is not read.
func TestThreadTotal(t *testing.T) {
	const thread = "01a255a3-7421-7d50-817c-28ace3939554"
	turns := func(id string, input int64) string {
		return `{"type":"thread.started","thread_id":"` + id + `"}
{"type":"turn.started"}
{"type":"turn.completed","usage":{"input_tokens":` + strconv.FormatInt(input, 10) + `,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":1}}
`
	}
	// A resume that failed before its first turn: the marker and no turn.
	marked := `{"type":"factory.thread_total","thread_id":"` + thread + `","usage":{"input_tokens":5,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":1}}
{"type":"thread.started","thread_id":"` + thread + `"}
`
	other := turns("01a255a3-0000-7000-8000-000000000000", 900)
	type log struct {
		name, body string
		age        time.Duration // before now
	}
	cases := []struct {
		name string
		logs []log
		want int64 // input tokens; 0 for none found
	}{
		{"in no other log", []log{{"a.log", other, time.Hour}}, 0},
		{"in one older log", []log{{"a.log", turns(thread, 100), 2 * time.Hour}, {"b.log", other, time.Hour}}, 100},
		{"newest has the largest", []log{
			{"c.log", turns(thread, 100), 3 * time.Hour},
			{"a.log", turns(thread, 300), time.Hour},
			{"b.log", turns(thread, 200), 2 * time.Hour},
		}, 300},
		{"older not read", []log{
			{"a.log", turns(thread, 10_000), 2 * time.Hour},
			{"b.log", turns(thread, 300), time.Hour},
		}, 300},
		{"newest has no completed turn", []log{
			{"a.log", turns(thread, 200), 2 * time.Hour},
			{"b.log", marked, time.Hour},
		}, 200},
	}
	now := time.Now()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, l := range c.logs {
				p := filepath.Join(dir, l.name)
				if err := os.WriteFile(p, []byte(l.body), 0o644); err != nil {
					t.Fatal(err)
				}
				mod := now.Add(-l.age)
				if err := os.Chtimes(p, mod, mod); err != nil {
					t.Fatal(err)
				}
			}
			run := filepath.Join(dir, "run.log")
			if err := os.WriteFile(run, []byte(turns(thread, 50_000)), 0o644); err != nil {
				t.Fatal(err)
			}
			total, ok, err := threadTotal(run, thread)
			if err != nil {
				t.Fatal(err)
			}
			if ok != (c.want != 0) || total.Input != c.want {
				t.Errorf("threadTotal = %+v, %v, want input %d", total, ok, c.want)
			}
		})
	}
}

// A resume that fails, or dies before its turn ends, appended to the log of
// a run that succeeded does not keep that run's result.
func TestParseCodexLogFailedResume(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", "codex", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	typed := read("typed.jsonl")
	cases := []struct {
		name     string
		log      string
		notFound bool
	}{
		{"not found", typed + read("not-found.jsonl"), true},
		{"died in its turn", typed + `{"type":"thread.started","thread_id":"01a255a3-7421-7d50-817c-28ace3939554"}` + "\n" + `{"type":"turn.started"}` + "\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var r agentrun.Result
			parseCodexLog(strings.NewReader(c.log), &r, time.Now())
			if r.Structured != nil || errors.Is(r.Err, agentrun.ErrSessionNotFound) != c.notFound || strings.Contains(r.Text, "smoke") {
				t.Fatalf("parseCodexLog = %+v (structured %s)", r, r.Structured)
			}
		})
	}
}

func TestCodexReset(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	now := time.Date(2026, 12, 8, 15, 0, 0, 0, loc)
	cases := []struct {
		name, msg string
		want      time.Time
	}{
		{"later today", "You’ve hit your usage limit. … try again at 4:05 PM.", time.Date(2026, 12, 8, 16, 5, 0, 0, loc)},
		{"tomorrow", "You’ve hit your usage limit. … try again at 2:26 PM.", time.Date(2026, 12, 9, 14, 26, 0, 0, loc)},
		{"morning", "try again at 9:00 AM.", time.Date(2026, 12, 9, 9, 0, 0, 0, loc)},
		{"a date", "… or try again at Dec 11th, 2026 2:40 PM.", time.Date(2026, 12, 11, 14, 40, 0, 0, loc)},
		{"a date in the first", "try again at Jan 1st, 2027 12:05 AM.", time.Date(2027, 1, 1, 0, 5, 0, 0, loc)},
		{"none", "You’ve hit your usage limit. Try again later.", time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := codexReset(c.msg, now); !got.Equal(c.want) {
				t.Fatalf("codexReset = %v, want %v", got, c.want)
			}
		})
	}
}

// resultSchemas are the result schemas the dispatcher sends to agents.
var resultSchemas = map[string]string{
	"implement": schema.For[contract.Implement](),
	"review":    schema.For[contract.Review](),
	"refine":    schema.For[contract.Refine](),
	"plan":      schema.For[contract.Plan](),
}

// checkStrict fails unless every object in the schema node v lists all its
// properties in required and takes no others.
func checkStrict(t *testing.T, path string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		if props, ok := x["properties"].(map[string]any); ok {
			var req []string
			for _, r := range x["required"].([]any) {
				req = append(req, r.(string))
			}
			for name := range props {
				if !slices.Contains(req, name) {
					t.Errorf("%s: %s is not required", path, name)
				}
			}
			if x["additionalProperties"] != false {
				t.Errorf("%s: additionalProperties is %v", path, x["additionalProperties"])
			}
		}
		for k, sub := range x {
			checkStrict(t, path+"/"+k, sub)
		}
	case []any:
		for _, sub := range x {
			checkStrict(t, path, sub)
		}
	}
}

func TestStrictSchema(t *testing.T) {
	cases := map[string]struct {
		in, want string
	}{
		"optional becomes nullable": {
			`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"integer"}},"required":["a"]}`,
			`{"additionalProperties":false,"properties":{"a":{"type":"string"},"b":{"type":["integer","null"]}},"required":["a","b"],"type":"object"}`},
		"optional enum takes null": {
			`{"type":"object","properties":{"then":{"type":"string","enum":["park","close"]}},"required":[]}`,
			`{"additionalProperties":false,"properties":{"then":{"enum":["park","close",null],"type":["string","null"]}},"required":["then"],"type":"object"}`},
		"nested in arrays": {
			`{"type":"object","properties":{"xs":{"type":"array","items":{"type":"object","properties":{"n":{"type":"integer"}}}}},"required":["xs"]}`,
			`{"additionalProperties":false,"properties":{"xs":{"items":{"additionalProperties":false,"properties":{"n":{"type":["integer","null"]}},"required":["n"],"type":"object"},"type":"array"}},"required":["xs"],"type":"object"}`},
		"no type": {
			`{"type":"object","properties":{"a":{"anyOf":[{"type":"string"},{"type":"integer"}]}}}`,
			`{"additionalProperties":false,"properties":{"a":{"anyOf":[{"anyOf":[{"type":"string"},{"type":"integer"}]},{"type":"null"}]}},"required":["a"],"type":"object"}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := StrictSchema(c.in)
			if err != nil || got != c.want {
				t.Fatalf("StrictSchema =\n%s, %v\nwant\n%s", got, err, c.want)
			}
		})
	}
	if _, err := StrictSchema("{"); err == nil {
		t.Fatal("no error for a schema that is not JSON")
	}
}

func TestCodexCanChooseEveryOutcomeByKind(t *testing.T) {
	got, err := StrictSchema(resultSchemas["implement"])
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties struct {
			Outcome struct {
				AnyOf []struct {
					Properties json.RawMessage
					Required   []string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	variants := doc.Properties.Outcome.AnyOf
	if len(variants) == 0 {
		t.Fatal("no outcome variants")
	}
	for _, v := range variants {
		if !strings.HasPrefix(string(v.Properties), `{"kind":`) || len(v.Required) == 0 || v.Required[0] != "kind" {
			t.Errorf("kind must come first in %v", v.Required)
		}
	}
}

// The rewrite of each result schema the dispatcher sends is a valid, strict
// JSON Schema, which takes a result with null for every optional field.
func TestStrictResultSchemas(t *testing.T) {
	for name, s := range resultSchemas {
		t.Run(name, func(t *testing.T) {
			got, err := StrictSchema(s)
			if err != nil {
				t.Fatal(err)
			}
			var doc any
			if err := json.Unmarshal([]byte(got), &doc); err != nil {
				t.Fatal(err)
			}
			checkStrict(t, "", doc)
			var js jsonschema.Schema
			if err := json.Unmarshal([]byte(got), &js); err != nil {
				t.Fatalf("not a JSON Schema: %v", err)
			}
			if _, err := js.Resolve(nil); err != nil {
				t.Fatalf("not a valid JSON Schema: %v", err)
			}
		})
	}
}

// A strict run returns null for an optional field; the typed result drops
// it, so the dispatcher's own schema check passes.
func TestCodexTypedResultPassesTheDispatcherCheck(t *testing.T) {
	question := `{"proposal":"p","ask":"a","options":[{"choice":"c","consequence":"q","then":null},{"choice":"d","consequence":"r","then":"close"}],"pick":"A","why":"w"}`
	cases := []struct {
		name, msg string
		decode    func([]byte) error
	}{
		{"implement done", `{"outcome":{"kind":"done","base_fails":null},"title":"t","summary":"s","criteria":[],"derived":[],"choices":[],"answers":[],"tested":"abc","reproduced":null,"discovered":[],"notes":""}`,
			func(b []byte) error { _, err := schema.Decode[contract.Implement](b); return err }},
		{"implement escalate, nested null", `{"outcome":{"kind":"escalate","question":` + question + `},"title":"t","summary":"s","criteria":[],"derived":[],"choices":[],"answers":[],"tested":"","reproduced":null,"discovered":[],"notes":""}`,
			func(b []byte) error { _, err := schema.Decode[contract.Implement](b); return err }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.decode([]byte(c.msg)) == nil {
				t.Fatal("the dispatcher's check takes the nulls: the case shows nothing")
			}
			got := typedResult(c.msg)
			if got == nil {
				t.Fatal("no typed result")
			}
			if err := c.decode(got); err != nil {
				t.Fatalf("%s: %v", got, err)
			}
		})
	}
}

func TestCodexTypedResultRejectsDuplicateProperties(t *testing.T) {
	for _, input := range []string{
		`{"label":"one","label":"two"}`,
		`{"nested":{"label":"one","label":"two"},"optional":null}`,
	} {
		if got := typedResult(input); got != nil {
			t.Errorf("typedResult(%s) = %s, want no result", input, got)
		}
	}
}

func TestCodexAsk(t *testing.T) {
	dir := t.TempDir()
	c := &Codex{Bin: fakeCodex(t)}
	if got, err := c.Ask(t.Context(), Query{Dir: dir, Model: "gpt-5.5-codex", Prompt: "hi", JSONSchema: `{"type":"object"}`}); err != nil || got != `{"word":"smoke"}` {
		t.Fatalf("Ask with a schema = %q, %v", got, err)
	}
	t.Setenv("FAKE_CODEX", "refused.jsonl")
	var meter agentrun.Result
	_, err := c.Ask(t.Context(), Query{Dir: dir, Model: "m", Prompt: "hi", JSONSchema: `{"type":"object"}`, Meter: &meter})
	if err == nil || meter.Usage.Tokens() != 360 || meter.Text != "" || meter.Structured != nil {
		t.Fatalf("invalid structured answer: meter %+v, error %v", meter, err)
	}
	if got, err := c.Ask(t.Context(), Query{Dir: dir, Model: "gpt-5.5-codex", Prompt: "hi"}); err != nil || got != "done" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	t.Setenv("FAKE_CODEX", "limit.jsonl")
	got, err := c.Ask(t.Context(), Query{Dir: dir, Model: "gpt-5.5-codex", Prompt: "hi"})
	if _, exited := errors.AsType[*exec.ExitError](err); !exited || !strings.Contains(err.Error(), "usage limit") {
		t.Fatalf("Ask = %q, %v", got, err)
	}
}

// Ask's run reads freely in Codex's read-only sandbox, with no hook.
func TestCodexAskReadsInTheSandbox(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	args := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + args + "'\necho '{\"type\":\"turn.started\"}'\necho '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}'\necho '{\"type\":\"turn.completed\"}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	q := Query{Dir: dir, Model: "m", Effort: "low", Prompt: "hi"}
	if got, err := (&Codex{Bin: bin}).Ask(t.Context(), q); err != nil || got != "ok" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	if !slices.Equal(got, (&Codex{}).Args(q.spec(), "hi", "")) || !slices.Contains(got, "--ephemeral") || !slices.Contains(got, `model_reasoning_effort="low"`) {
		t.Fatalf("Ask's args %q", got)
	}
	for _, a := range got {
		if strings.Contains(a, "hook") {
			t.Fatalf("Ask's run has a hook: %q", got)
		}
	}
}

func TestCodexProbe(t *testing.T) {
	c := &Codex{Bin: fakeCodex(t)}
	s := Spec{Model: "gpt-5.5-codex"}
	if err := c.Probe(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_CODEX", "limit.jsonl")
	err := c.Probe(t.Context(), s)
	if _, ok := errors.AsType[*agentrun.LimitError](err); !ok {
		t.Fatalf("Probe at the limit = %v", err)
	}
	t.Setenv("FAKE_CODEX", "not-found.jsonl")
	if err := c.Probe(t.Context(), s); err == nil {
		t.Fatal("a failed probe reported no error")
	}
	if ProbeContained("codex") {
		t.Fatal("codex's probe asks in a container")
	}
}

// The factory starts codex only headless, so factory plan cannot run on it.
func TestCodexHasNoInteractiveSession(t *testing.T) {
	if _, err := (&Codex{}).Interactive(Spec{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Interactive = %v, want errors.ErrUnsupported", err)
	}
}
