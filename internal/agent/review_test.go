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
		"codex":  "review --base abc123 -o " + container.ReviewDraft,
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
				if !slices.Contains(got, container.ReviewReport) {
					t.Errorf("missing report path in %q", got)
				}
				if has := strings.Contains(line, container.NoReviewToResume); has != resume {
					t.Errorf("resumes only after a report: %v, want %v\n%q", has, resume, got)
				}
			})
		}
	}
}

func TestReviewReports(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"bash", "jq", "cat"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	const claudeOK = `{"type": "result", "is_error": false, "result": "two findings"}`
	const agyOK = `{"event": "result", "result": {"status": "SUCCESS", "response": "two findings"}}`
	for _, tc := range []struct {
		name, filter, stream string
		ok                   bool
	}{
		{name: "claude", filter: claudeReport, stream: claudeOK, ok: true},
		{name: "agy", filter: agyReport, stream: agyOK, ok: true},
		{name: "last result failed", filter: claudeReport, stream: claudeOK + "\n" + `{"type":"result","is_error":true,"result":"failed"}`},
		{name: "agy error", filter: agyReport, stream: `{"event":"result","result":{"status":"ERROR","response":"failed"}}`},
		{name: "empty result", filter: claudeReport, stream: `{"type":"result","is_error":false,"result":" "}`},
		{name: "nested result", filter: agyReport, stream: `{"event":"step_update","step_update":` + agyOK + `}`},
		{name: "partial stream", filter: claudeReport, stream: claudeOK + "\n" + `{"type":"result"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := container.AfterReview([]string{"cat"}, tc.filter, "echo", "skill started")
			path := filepath.Join(t.TempDir(), "review-report")
			args[slices.Index(args, container.ReviewReport)] = path
			cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
			cmd.Stdin = strings.NewReader(tc.stream + "\n")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok || strings.Contains(string(out), "skill started") != tc.ok {
				t.Fatalf("skill should start = %v, got %v\n%s", tc.ok, err, out)
			}
			report, err := os.ReadFile(path)
			if tc.ok {
				if err != nil || string(report) != "two findings\n" {
					t.Errorf("report = %q, err = %v", report, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected report = %q, err = %v", report, err)
			}
		})
	}
}

// A review run's log holds the built-in review's turn, then the skill's: the
// result, the session and the limit are the skill's, and the cost is both.
func TestParseReviewThenSkill(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "run.log")
		writeFile(t, p, container.ReviewStarted+"\n"+`{"type":"system","subtype":"init","session_id":"review","model":"m"}
{"type":"result","is_error":false,"result":"2 findings","session_id":"review","model_usage_since_last_result":{"m":{"costUSD":1.5}}}
`+container.ReviewReady+`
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
		writeFile(t, p, container.ReviewStarted+"\n"+`{"type":"system","subtype":"init","session_id":"review","model":"m"}
{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1796200000","session_id":"review"}
`)
		var r agentrun.Result
		parseLog(p, &r, time.Now())
		if limitOf(r) == nil || r.Structured != nil || r.SessionID != "" || !errors.Is(r.Err, errReviewStopped) {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("codex", func(t *testing.T) {
		log := container.ReviewStarted + "\n" + `{"type":"thread.started","thread_id":"review"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"agent_message","text":"- [P1] a bug"}}
{"type":"turn.completed","usage":{"input_tokens":0,"cached_input_tokens":0,"output_tokens":0}}
{"type":"factory.review_usage","thread_id":"rollout-x.jsonl","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":5}}
` + container.ReviewReady + `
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

func TestReviewCannotSupplySkillOutput(t *testing.T) {
	t.Parallel()
	start := map[string]string{
		"Claude": `{"type":"system","subtype":"init","session_id":"review"}`,
		"Codex":  `{"type":"thread.started","thread_id":"review"}`,
		"agy":    `{"event":"init","conversation_id":"review"}`,
	}
	for _, tc := range providerCompletionCases() {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.log")
			review := container.ReviewStarted + "\n" + start[tc.name] + "\n" + tc.first
			skill := review + container.ReviewReady + "\n"
			for _, log := range []string{review, skill} {
				writeFile(t, path, log)
				got := RecoverResult(tc.backend, path, time.Now())
				if got.Structured != nil || got.SessionID != "" || got.Text != "" {
					t.Errorf("built-in supplied skill output %s or session %q", got.Structured, got.SessionID)
				}
			}
			writeFile(t, path, skill+tc.last)
			if got := RecoverResult(tc.backend, path, time.Now()); string(got.Structured) != `{"marker":"new"}` {
				t.Fatalf("skill output = %s, error = %v", got.Structured, got.Err)
			}
		})
	}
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
		"quoted":    {log: "previous error: " + container.NoReviewToResume + "\n", code: 1},
		"succeeded": {log: container.NoReviewToResume + "\n", code: 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "run.log")
			writeFile(t, p, c.log)
			r := agentrun.Result{ExitCode: c.code}
			parseLog(p, &r, time.Now())
			if got := errors.Is(r.Err, agentrun.ErrSessionNotFound); got != c.want {
				t.Errorf("session not found: %v, want %v", got, c.want)
			}
		})
	}
	t.Run("past attempt", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "run.log")
		earlier := container.NoReviewToResume + "\n"
		writeFile(t, path, earlier+"another error\n")
		if err := (runAttempt{Start: int64(len(earlier))}).save(path); err != nil {
			t.Fatal(err)
		}
		r := agentrun.Result{ExitCode: 1}
		parseLog(path, &r, time.Now())
		if errors.Is(r.Err, agentrun.ErrSessionNotFound) {
			t.Fatal("an earlier attempt invalidated this session")
		}
	})
}

// Codex's built-in review reports its usage only in its thread's rollout:
// the factory adds a line for each thread the review began, and keeps the
// review's exit code, unless the review was interrupted.
func TestCodexReviewUsage(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	const rollout = `mkdir -p "$CODEX_HOME/sessions/new" && printf '%s\n' ` +
		`'{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":5,"output_tokens":1}}}}' ` +
		`'{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":3},"last_token_usage":{"input_tokens":5}}}}' ` +
		`> "$CODEX_HOME/sessions/new/rollout-new.jsonl"; `
	const usage = `{"type":"factory.review_usage","thread_id":"rollout-new.jsonl","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":3}}` + "\n"
	for name, c := range map[string]struct {
		review string
		code   int
		want   string
	}{
		"counted":                      {review: rollout + `echo reviewed > "$R"; echo reviewed; exit 3`, code: 3, want: "reviewed\n" + usage},
		"interrupted":                  {review: rollout + `echo 'Review was interrupted. Please re-run /review.' > "$R"`, code: 1, want: usage},
		"finding quoting interruption": {review: rollout + `echo 'Handle "Review was interrupted" in the adapter.' > "$R"`, want: usage},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			// A thread from before the review is not the review's.
			writeFile(t, filepath.Join(home, "sessions", "old", "rollout-old.jsonl"),
				`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":99}}}}`+"\n")
			report := filepath.Join(t.TempDir(), "review-report")
			t.Setenv("R", report)
			args := codexReviewUsage(report, []string{"sh", "-c", c.review})
			out, err := exec.Command(args[0], args[1:]...).Output()
			code := 0
			if ee, ok := errors.AsType[*exec.ExitError](err); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != c.code || string(out) != c.want {
				t.Errorf("exit %d, output\n%s\nwant exit %d, output\n%s", code, out, c.code, c.want)
			}
		})
	}
}
