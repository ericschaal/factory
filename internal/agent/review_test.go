package agent

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

// A container run with Review starts with the provider's built-in review of
// that commit; a resume does not.
func TestReviewFirst(t *testing.T) {
	args := map[string]func(Spec) ([]string, error){
		"claude": func(s Spec) ([]string, error) { return (&Claude{}).ContainerArgs(s, testName) },
		"codex":  func(s Spec) ([]string, error) { return (&Codex{}).ContainerArgs(s, testName) },
		"agy":    func(s Spec) ([]string, error) { return (&Agy{}).ContainerArgs(s, testName, "go") },
	}
	review := map[string]string{
		"claude": "/code-review high abc123",
		"codex":  "'review' '--ephemeral' '--base' 'abc123' '-o' '" + container.ReviewReport + "'",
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
{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":5}}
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
