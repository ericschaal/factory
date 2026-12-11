package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

// A container run with Review starts with the provider's built-in review of
// that commit; a resume does not, and goes ahead only once it has reported.
func TestReviewFirst(t *testing.T) {
	args := map[string]func(Spec) ([]string, error){
		"claude": func(s Spec) ([]string, error) { return (&Claude{}).ContainerArgs(s, testName) },
		"codex":  func(s Spec) ([]string, error) { return (&Codex{}).ContainerArgs(s, testName) },
		"agy":    func(s Spec) ([]string, error) { return (&Agy{}).ContainerArgs(s, testName, "go") },
	}
	review := map[string]string{
		"claude": "/code-review high abc123",
		"codex":  "'review' '--base' 'abc123' '-o' '" + container.ReviewReport + "'",
		"agy":    "-p=/review-agent Review the changes from commit abc123 to HEAD",
	}
	for provider, build := range args {
		for _, resume := range []bool{false, true} {
			name := provider + "/new"
			if resume {
				name = provider + "/resume"
			}
			t.Run(name, func(t *testing.T) {
				s := Spec{Model: "m", Prompt: "/work/.factory/brief.md", SessionID: "s1", Resume: resume, Review: "abc123", Container: testContainer()}
				got, err := build(s)
				if err != nil {
					t.Fatal(err)
				}
				line := strings.Join(got, " ")
				if has := strings.Contains(line, review[provider]); has == resume {
					t.Errorf("review in the command: %v, want %v\n%q", has, !resume, got)
				}
				if has := slices.Contains(got, container.ReviewReport) || strings.Contains(line, "f="+"'"+container.ReviewReport+"'"); has == resume {
					t.Errorf("waits for the report: %v, want %v\n%q", has, !resume, got)
				}
				if has := strings.Contains(line, container.NoReviewToResume); has != resume {
					t.Errorf("resumes only after a report: %v, want %v\n%q", has, resume, got)
				}
			})
		}
	}
}

// A review run's log holds the built-in review's turn, then the skill's: the
// result, the session and the limit are the skill's, and the cost is both.
func TestParseReviewThenSkill(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "run.log")
		writeFile(t, p, `{"type":"system","subtype":"init","session_id":"review","model":"m"}
{"type":"result","is_error":false,"result":"2 findings","session_id":"review","model_usage_since_last_result":{"m":{"costUSD":1.5}}}
{"type":"system","subtype":"init","session_id":"skill","model":"m"}
{"type":"result","is_error":false,"result":"done","session_id":"skill","structured_output":{"verdict":"merge"},"model_usage_since_last_result":{"m":{"costUSD":0.5}}}
`)
		var r agentrun.Result
		parseLog(p, &r, time.Now())
		if r.SessionID != "skill" || string(r.Structured) != `{"verdict":"merge"}` || r.Usage.CostUSD != 2 || r.Err != nil {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("claude stopped in the review", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "run.log")
		writeFile(t, p, `{"type":"system","subtype":"init","session_id":"review","model":"m"}
{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1796200000","session_id":"review"}
`)
		var r agentrun.Result
		parseLog(p, &r, time.Now())
		if limitOf(r) == nil || r.Structured != nil {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("codex", func(t *testing.T) {
		log := `{"type":"thread.started","thread_id":"review"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"agent_message","text":"- [P1] a bug"}}
{"type":"turn.completed","usage":{"input_tokens":0,"cached_input_tokens":0,"output_tokens":0}}
{"type":"factory.review_usage","thread_id":"rollout-x.jsonl","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":5}}
{"type":"thread.started","thread_id":"skill"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"agent_message","text":"{\"verdict\":\"changes\"}"}}
{"type":"turn.completed","usage":{"input_tokens":20,"cached_input_tokens":0,"output_tokens":5}}
`
		var r agentrun.Result
		parseCodexLog(strings.NewReader(log), &r, time.Now())
		if r.SessionID != "skill" || string(r.Structured) != `{"verdict":"changes"}` || r.Usage.Input != 30 || r.Usage.Output != 10 {
			t.Fatalf("%+v", r)
		}
	})
}

// A resumed review run that found no report from the built-in review is a
// session not found, so it starts over; any other failure stays as it is.
func TestNoReviewToResume(t *testing.T) {
	for name, c := range map[string]struct {
		log  string
		code int
		want bool
	}{
		"no report": {log: container.NoReviewToResume + "\n", code: 1, want: true},
		"other":     {log: "boom\n", code: 1},
		"succeeded": {log: container.NoReviewToResume + "\n", code: 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "run.log")
			writeFile(t, p, c.log)
			r := agentrun.Result{ExitCode: c.code}
			noReviewToResume(func(string, *agentrun.Result, time.Time) {})(p, &r, time.Now())
			if got := errors.Is(r.Err, agentrun.ErrSessionNotFound); got != c.want {
				t.Errorf("session not found: %v, want %v", got, c.want)
			}
		})
	}
}

// Codex's built-in review reports its usage only in its thread's rollout:
// the factory adds a line for each thread the review wrote, and keeps the
// review's exit code.
func TestCodexReviewUsage(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	old := filepath.Join(home, "sessions", "old", "rollout-old.jsonl")
	writeFile(t, old, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":99}}}}`+"\n")
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	review := `mkdir -p "$CODEX_HOME/sessions/new" && printf '%s\n' ` +
		`'{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":5,"output_tokens":1}}}}' ` +
		`'{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":3},"last_token_usage":{"input_tokens":5}}}}' ` +
		`> "$CODEX_HOME/sessions/new/rollout-new.jsonl"; echo reviewed; exit 3`
	args := codexReviewUsage([]string{"sh", "-c", review})
	out, err := exec.Command(args[0], args[1:]...).Output()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("exit %v, want the review's 3", err)
	}
	want := "reviewed\n" + `{"type":"factory.review_usage","thread_id":"rollout-new.jsonl","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":3}}` + "\n"
	if string(out) != want {
		t.Errorf("output\n%s\nwant\n%s", out, want)
	}
}
