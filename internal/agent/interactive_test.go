package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInteractiveUsage(t *testing.T) {
	dir := t.TempDir()
	const msg = `{"type":"assistant","message":{"id":"a","model":"claude-opus-5-6","usage":{"input_tokens":11}}}`
	main, sub := filepath.Join(dir, "main.jsonl"), filepath.Join(dir, "sub.jsonl")
	for path, data := range map[string]string{
		main: msg + "\n" + msg,
		sub:  `{"type":"assistant","message":{"id":"b","model":"other","usage":{"output_tokens":17}}}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := InteractiveUsage(main, sub, filepath.Join(dir, "missing.jsonl"))
	if err != nil || got.Usage.Input != 11 || got.ByModel["other"].Output != 17 || !got.Usage.NoPrice {
		t.Fatalf("plan usage %+v err %v", got, err)
	}
}
