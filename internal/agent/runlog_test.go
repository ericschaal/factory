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

func TestProviderLogReadFailureClearsResult(t *testing.T) {
	for _, test := range []struct {
		name, first, last string
		parse             func(string) agentrun.Result
	}{
		{"Claude",
			"{\"type\":\"result\",\"structured_output\":{\"marker\":\"old\"}}\n",
			"{\"type\":\"result\",\"structured_output\":{\"marker\":\"new\"}}\n",
			func(path string) agentrun.Result { return (&Claude{}).Parse(path, time.Now()) }},
		{"Codex",
			codexAuditResult("old"), codexAuditResult("new"),
			func(path string) agentrun.Result { return (&Codex{}).Parse(path, time.Now()) }},
		{"agy",
			"{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"marker\":\"old\"}}}\n",
			"{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"marker\":\"new\"}}}\n",
			func(path string) agentrun.Result { return (&Agy{}).Parse(path, time.Now()) }},
	} {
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
			result := test.parse(path)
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
