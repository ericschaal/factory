package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

func TestClaudeOpenAttemptDoesNotReturnPreviousResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	log := []byte(`{"type":"system","subtype":"init","session_id":"first"}
{"type":"result","subtype":"success","session_id":"first","structured_output":{"marker":"old"}}
{"type":"system","subtype":"init","session_id":"current"}
`)
	if err := os.WriteFile(path, log, 0600); err != nil {
		t.Fatal(err)
	}
	result := (&Claude{}).Parse(path, time.Now())
	if result.Structured != nil || result.SessionID != "current" {
		t.Errorf("open attempt returned payload=%s session=%q; want no payload and the current session", result.Structured, result.SessionID)
	}
}

func TestFailedTurnCannotSupplyResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		provider Backend
		log      string
	}{
		{&Claude{}, `{"type":"result","is_error":true,"structured_output":{"verdict":"merge"}}`},
		{&Agy{}, `{"event":"result","result":{"status":"ERROR","structured_output":{"verdict":"merge"}}}`},
		{&Codex{}, codexAuditResult("old") + `{"type":"turn.failed"}`},
	} {
		path := filepath.Join(t.TempDir(), "run.log")
		writeFile(t, path, tc.log)
		if got := tc.provider.Parse(path, time.Now()); !got.IsError || got.Structured != nil {
			t.Errorf("%T returned %s for a failed turn (isError %t)", tc.provider, got.Structured, got.IsError)
		}
	}
}

func providerCompletionCases() []struct {
	name, first, last string
	backend           Backend
} {
	return []struct {
		name, first, last string
		backend           Backend
	}{
		{"Claude",
			"{\"type\":\"result\",\"structured_output\":{\"marker\":\"old\"}}\n",
			"{\"type\":\"result\",\"structured_output\":{\"marker\":\"new\"}}\n",
			&Claude{}},
		{"Codex",
			codexAuditResult("old"), codexAuditResult("new"),
			&Codex{}},
		{"agy",
			"{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"marker\":\"old\"}}}\n",
			"{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"marker\":\"new\"}}}\n",
			&Agy{}},
	}
}

func TestProviderLogReadFailureClearsResult(t *testing.T) {
	for _, test := range providerCompletionCases() {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.jsonl")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			largeLogLine := append(bytes.Repeat([]byte{'x'}, (16<<20)+1), '\n')
			if _, err := f.WriteString(test.first); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(largeLogLine); err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(test.last); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			result := test.backend.Parse(path, time.Now())
			if !errors.Is(result.Err, agentrun.ErrLogRead) || result.Structured != nil {
				t.Errorf("payload=%s, read error=%v; want a read error and no result", result.Structured, result.Err)
			}
		})
	}
}

func codexAuditResult(marker string) string {
	body, _ := json.Marshal(map[string]string{"marker": marker})
	message, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]string{"type": "agent_message", "text": string(body)}})
	return "{\"type\":\"turn.started\"}\n" + string(message) + "\n{\"type\":\"turn.completed\"}\n"
}

func TestRecoverResultRequiresCurrentAttemptExit(t *testing.T) {
	for _, tc := range providerCompletionCases() {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.log")
			writeFile(t, path, tc.first)
			if got := RecoverResult(tc.backend, path, time.Now()); got.Structured == nil {
				t.Fatal("older runs without an attempt record must remain recoverable")
			}
			attempt := runAttempt{Start: int64(len(tc.first))}
			if err := attempt.save(path); err != nil {
				t.Fatal(err)
			}
			if got := tc.backend.Parse(path, time.Now()); got.Structured != nil {
				t.Fatalf("unstarted attempt reused the prior result: %s", got.Structured)
			}
			// The provider emitted a result, but the supervisor hasn't observed the process exit yet.
			writeFile(t, path, tc.first+tc.last)
			if got := RecoverResult(tc.backend, path, time.Now()); got.Structured != nil {
				t.Fatalf("recovered a result from a process whose exit wasn't recorded: %s", got.Structured)
			}
			attempt.Complete = true
			attempt.ExitCode = 2
			if err := attempt.save(path); err != nil {
				t.Fatal(err)
			}
			got := RecoverResult(tc.backend, path, time.Now())
			if string(got.Structured) != `{"marker":"new"}` || got.ExitCode != 2 || got.Err != nil {
				t.Fatalf("did not recover the final attempt: %+v", got)
			}
		})
	}
}

func TestRecoverResultSkipsOversizedEarlierAttempt(t *testing.T) {
	for _, tc := range providerCompletionCases() {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run.jsonl")
			older := append([]byte(tc.first), bytes.Repeat([]byte{'x'}, (16<<20)+1)...)
			older = append(older, '\n')
			if err := os.WriteFile(path, append(older, tc.last...), 0o600); err != nil {
				t.Fatal(err)
			}
			attempt := runAttempt{Start: int64(len(older)), Complete: true}
			if err := attempt.save(path); err != nil {
				t.Fatal(err)
			}
			got := RecoverResult(tc.backend, path, time.Now())
			if string(got.Structured) != `{"marker":"new"}` || got.Err != nil {
				t.Fatalf("did not recover the current result: %+v", got)
			}
		})
	}
}
