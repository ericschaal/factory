package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInteractiveUsage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	id := NewSessionID()
	project := filepath.Join(dir, "projects", "test")
	if err := os.MkdirAll(filepath.Join(project, id, "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	const msg = `{"type":"assistant","message":{"id":"a","model":"claude-opus-5-6","usage":{"input_tokens":11}}}`
	for path, data := range map[string]string{
		id + ".jsonl":                   msg + "\n" + msg,
		id + "/subagents/agent-1.jsonl": `{"type":"assistant","message":{"id":"b","model":"other","usage":{"output_tokens":17}}}`,
		NewSessionID() + ".jsonl":       `{"type":"assistant","message":{"id":"c","model":"other","usage":{"input_tokens":77}}}`,
	} {
		if err := os.WriteFile(filepath.Join(project, path), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := InteractiveUsage(id)
	if err != nil || got.Usage.Input != 11 || got.ByModel["other"].Output != 17 || !got.Usage.NoPrice {
		t.Fatalf("plan usage %+v err %v", got, err)
	}
	if _, err := InteractiveUsage("*"); err == nil {
		t.Fatal("accepted wildcard session")
	}
}
