package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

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

func TestCodexContainerReset(t *testing.T) {
	east := time.FixedZone("east", 2*3600)
	west := time.FixedZone("west", -5*3600)
	clock := time.Date(2026, 12, 8, 14, 26, 0, 0, time.UTC)
	dated := time.Date(2026, 12, 11, 14, 40, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, file string
		now, want  time.Time
	}{
		{"clock east", "limit-clock.jsonl", clock.Add(-time.Hour).In(east), clock},
		{"clock west", "limit-clock.jsonl", clock.Add(-time.Hour).In(west), clock},
		{"date east", "limit.jsonl", clock.In(east), dated},
		{"date west", "limit.jsonl", clock.In(west), dated},
		{"past midnight on host", "limit-clock.jsonl", time.Date(2026, 12, 9, 1, 0, 0, 0, east), clock.AddDate(0, 0, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join("testdata", "codex", tc.file)
			if got := resetOf(RecoverResult(&Codex{}, path, tc.now)); !got.Equal(tc.want) {
				t.Fatalf("reset %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexConfinedReset(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("east", 2*3600)
	t.Cleanup(func() { time.Local = local })

	dir := t.TempDir()
	c := &Codex{Bin: fakeCodex(t)}
	run, err := c.Start(t.Context(), Spec{
		Dir: dir, Prompt: "go", Confined: true, LogPath: filepath.Join(dir, "run.log"),
		Env: []string{"FAKE_CODEX=limit.jsonl"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 11, 14, 40, 0, 0, time.Local)
	if got := resetOf(run.Wait()); !got.Equal(want) {
		t.Fatalf("reset %v, want %v", got, want)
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
