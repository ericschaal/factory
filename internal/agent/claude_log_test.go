package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

func TestParseLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	writeFile(t, p, `No conversation found with session ID: abc
{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"abc","errors":["No conversation found with session ID: abc"]}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if !errors.Is(r.Err, agentrun.ErrSessionNotFound) || !r.IsError || (limitOf(r) != nil) {
		t.Fatalf("%+v", r)
	}
	writeFile(t, p, `{"type":"assistant"}
{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1796200000","session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil || resetOf(r).Unix() != 1796200000 {
		t.Fatalf("%+v", r)
	}
	// A limit word in the agent's normal final message is not a limit.
	writeFile(t, p, `{"type":"result","is_error":false,"result":"Added retry for the rate limit response","session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) != nil {
		t.Fatalf("false limit: %+v", r)
	}
}

// The CLI's 5-hour limit, as it ended factory-eiz's review on 2026-12-02:
// the wording matched no pattern, so the run read as "no result".
func TestParseLogUsageLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	writeFile(t, p, `{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400,"rateLimitType":"five_hour"},"session_id":"s"}
{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)"}]},"error":"rate_limit","session_id":"s"}
{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error_type":"rate_limit_error","api_error":"usage_limit_reached","result":"You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)","session_id":"s"}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil || resetOf(r).Unix() != 1796225400 {
		t.Fatalf("%+v", r)
	}
	// Typed error with a wording no pattern knows, and no event: still a limit.
	writeFile(t, p, `{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"agentrun.Quota spent","session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if limitOf(r) == nil {
		t.Fatalf("%+v", r)
	}
	// A limit hit earlier, then a resumed turn that succeeds: not a limit.
	writeFile(t, p, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400},"session_id":"s"}
{"type":"result","is_error":true,"api_error_type":"rate_limit_error","result":"agentrun.Quota spent","session_id":"s"}
{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if (limitOf(r) != nil) || r.Structured == nil {
		t.Fatalf("%+v", r)
	}
}

func TestClaudeLimitBeforeResult(t *testing.T) {
	t.Parallel()
	const rejected = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796225400}}` + "\n"
	const allowed = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796225400}}` + "\n"
	reset := time.Unix(1796225400, 0)
	for _, tt := range []struct {
		name, stream string
		limited      bool
		reset        time.Time
	}{
		{"interrupted", rejected, true, reset},
		{"rejected without a reset", `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}`, true, time.Time{}},
		{"generic final error", rejected + `{"type":"result","is_error":true,"result":"unavailable"}`, true, reset},
		{"allowed", allowed, false, time.Time{}},
		{"recovered", rejected + allowed, false, time.Time{}},
		{"resumed", rejected + `{"type":"system","subtype":"init"}`, false, time.Time{}},
		{"completed", rejected + `{"type":"result","is_error":false,"result":"done"}`, false, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var r agentrun.Result
			parseClaudeLogFrom(strings.NewReader(tt.stream), 0, &r, time.Now())
			limit := limitOf(r)
			if (limit != nil) != tt.limited {
				t.Fatalf("limit = %v, want limited %t", limit, tt.limited)
			}
			if limit != nil && (limit.Line == "" || !limit.Reset.Equal(tt.reset)) {
				t.Errorf("limit = %v, want a reason and reset %v", limit, tt.reset)
			}
		})
	}
}

// The run is judged on its last turn: stderr cannot turn a turn that
// succeeded into a limit, nor an earlier turn's limit outlive a resume.
func TestParseLogLastTurn(t *testing.T) {
	const done = `{"outcome":"done"}`
	for _, c := range []struct {
		log            string
		wantLimit      bool
		wantStructured string
	}{
		{"success-stderr-limit.jsonl", false, done},
		{"success-trailing-stderr.jsonl", false, done},
		{"resumed-success.jsonl", false, done},
		{"resumed-after-trailing-stderr-failed.jsonl", false, ""},
		{"resumed-after-trailing-stderr-open.jsonl", false, ""},
		{"resumed-open-limit.jsonl", true, ""},
		{"failed-stderr-limit.jsonl", true, ""},
	} {
		t.Run(strings.TrimSuffix(c.log, ".jsonl"), func(t *testing.T) {
			var r agentrun.Result
			parseLog(filepath.Join("testdata", "claude", c.log), &r, time.Now())
			if (limitOf(r) != nil) != c.wantLimit {
				t.Fatalf("limit %v (%q), want %v", (limitOf(r) != nil), lineOf(r), c.wantLimit)
			}
			if c.wantLimit && resetOf(r).Unix() != 1796200000 {
				t.Errorf("reset %v, want 1796200000", resetOf(r))
			}
			if string(r.Structured) != c.wantStructured {
				t.Errorf("structured %s, want %s", r.Structured, c.wantStructured)
			}
		})
	}
}

// A run killed before its first result still names its session, so the
// next run can resume it.
func TestParseLogStoppedBeforeResult(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	writeFile(t, p, `{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s-1"}
{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":10,"output_tokens":5}},"session_id":"s-1"}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if r.SessionID != "s-1" || r.Structured != nil || r.Usage.Input != 10 {
		t.Fatalf("%+v", r)
	}
}

func TestParseLogStructured(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	// A run, then a repair turn resumed into the same log: the last result wins.
	writeFile(t, p, `{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
{"type":"system","subtype":"init","model":"claude-opus-x","session_id":"s"}
{"type":"result","subtype":"success","result":"I could not","session_id":"s"}
`)
	var r agentrun.Result
	parseLog(p, &r, time.Now())
	if r.Structured != nil || r.Model != "claude-opus-x" {
		t.Fatalf("%+v", r)
	}
	writeFile(t, p, `{"type":"result","subtype":"success","structured_output":{"verdict":"merge"},"session_id":"s"}
`)
	r = agentrun.Result{}
	parseLog(p, &r, time.Now())
	if string(r.Structured) != `{"verdict":"merge"}` {
		t.Fatalf("%s", r.Structured)
	}
}

func TestParseLogUsage(t *testing.T) {
	const (
		// A result reports the session's whole cost in total_cost_usd, and
		// what this turn used in model_usage_since_last_result.
		turn1 = `{"type":"result","total_cost_usd":5,"model_usage_since_last_result":{"m":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":30,"cacheCreationInputTokens":4,"costUSD":0.5}}}`
		turn2 = `{"type":"result","total_cost_usd":5.25,"model_usage_since_last_result":{"m":{"inputTokens":1,"outputTokens":1,"cacheReadInputTokens":10,"cacheCreationInputTokens":2,"costUSD":0.25}}}`
		// A result with nothing used since the last one, as after a background
		// task's notice.
		empty = `{"type":"result","total_cost_usd":5.25,"model_usage_since_last_result":null}`
		// A message streamed in parts repeats its id.
		msgA1 = `{"type":"assistant","message":{"id":"a","usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":100,"cache_creation_input_tokens":10}}}`
		msgA2 = `{"type":"assistant","message":{"id":"a","usage":{"input_tokens":1,"output_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":10}}}`
		msgB  = `{"type":"assistant","message":{"id":"b","usage":{"input_tokens":2,"output_tokens":5,"cache_read_input_tokens":200,"cache_creation_input_tokens":20}}}`
	)
	for _, tt := range []struct {
		name  string
		lines []string
		want  agentrun.Usage
	}{
		{"one turn", []string{msgA1, turn1}, agentrun.Usage{CostUSD: 0.5, Input: 1, Output: 2, CacheRead: 30, CacheWrite: 4}},
		{"no model breakdown", []string{msgA1, msgA2, empty}, agentrun.Usage{Input: 1, Output: 3, CacheRead: 100, CacheWrite: 10, Unpriced: true}},
		{"repair turn adds its own use", []string{turn1, empty, turn2}, agentrun.Usage{CostUSD: 0.75, Input: 2, Output: 3, CacheRead: 40, CacheWrite: 6}},
		{"stopped before any result", []string{msgA1, msgA2, msgB}, agentrun.Usage{Input: 3, Output: 8, CacheRead: 300, CacheWrite: 30, Unpriced: true}},
		{"stopped after a result", []string{msgA1, turn1, msgB}, agentrun.Usage{CostUSD: 0.5, Input: 3, Output: 7, CacheRead: 230, CacheWrite: 24, Unpriced: true}},
		{"no turns", nil, agentrun.Usage{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "run.log")
			if err := os.WriteFile(p, []byte(strings.Join(tt.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var r agentrun.Result
			parseLog(p, &r, time.Now())
			if r.Usage != tt.want {
				t.Errorf("usage %+v, want %+v", r.Usage, tt.want)
			}
		})
	}
}

func TestClaudeUsageByModel(t *testing.T) {
	const log = `{"type":"assistant","message":{"id":"a","model":"author","usage":{"input_tokens":100}}}
{"type":"result","model_usage_since_last_result":{"author":{"inputTokens":3,"costUSD":1},"helper":{"inputTokens":4,"costUSD":2}}}
{"type":"assistant","message":{"id":"b","model":"helper","usage":{"output_tokens":5}}}`
	var r agentrun.Result
	parseClaudeLogFrom(strings.NewReader(log), 0, &r, time.Now())
	if r.Usage.Tokens() != 12 || r.ByModel["author"].CostUSD != 1 || r.ByModel["author"].Unpriced ||
		r.ByModel["helper"].Tokens() != 9 || !r.ByModel["helper"].Unpriced {
		t.Fatal(r.ByModel)
	}
}

func TestLimitReset(t *testing.T) {
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.Local)
	const message = "API Error: 400 You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC."
	if got := limitReset(message, now); !isLimit(message) || !got.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("API usage reset = %v, want the UTC date supplied by Claude", got)
	}
	if got := limitReset(strings.Replace(message, "UTC", "PST", 1), now); !got.IsZero() {
		t.Errorf("guessed a UTC date for a different time zone: %v", got)
	}
	if got := limitReset("You've hit your limit · resets 5pm", now); got.Hour() != 17 || got.Day() != 1 {
		t.Errorf("5pm: %v", got)
	}
	if got := limitReset("limit resets at 9:30am", now); got.Hour() != 9 || got.Minute() != 30 || got.Day() != 2 {
		t.Errorf("9:30am tomorrow: %v", got)
	}
	if !isLimit("You've hit your 5-hour limit · resets 4:30pm (Europe/Paris)") {
		t.Error("5-hour limit wording")
	}
	if !limitReset("usage limit reached", now).IsZero() {
		t.Error("no time given")
	}
}
