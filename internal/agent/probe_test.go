package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// fakeClaude is a claude binary that prints a recorded stream-json log and
// exits with code.
func fakeClaude(t *testing.T, log string, code int) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("testdata", "probe", log))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\ncat '" + abs + "'\nexit " + string(rune('0'+code)) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestProbeNeedsCompleteTurn(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh binary")
	}
	for _, tc := range []struct {
		name, output string
	}{
		{"claude", `{"type":"system","subtype":"init","session_id":"x"}`},
		{"codex", `{"type":"item.completed","item":{"type":"agent_message","text":"OK"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), tc.name)
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+tc.output+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			var b Backend = &Claude{Bin: bin}
			if tc.name == "codex" {
				b = &Codex{Bin: bin}
			}
			if err := b.Probe(t.Context(), Spec{Model: "m"}); err == nil {
				t.Fatal("incomplete probe lifted the limit")
			}
		})
	}
}

func TestClaudeProbe(t *testing.T) {
	for _, c := range []struct {
		name      string
		log       string
		code      int
		wantLimit bool
		wantReset time.Time
		wantErr   bool
	}{
		{"limit holds", "limited.jsonl", 1, true, time.Unix(1796314200, 0), false},
		{"limit lifted", "allowed.jsonl", 0, false, time.Time{}, false},
		{"probe failed", "allowed.jsonl", 2, false, time.Time{}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := (&Claude{Bin: fakeClaude(t, c.log, c.code)}).Probe(t.Context(), Spec{Model: "claude-opus-5-5"})
			l, limited := errors.AsType[*agentrun.LimitError](err)
			if limited != c.wantLimit || (err != nil && !limited) != c.wantErr {
				t.Fatalf("probe = %v, want limit %v, error %v", err, c.wantLimit, c.wantErr)
			}
			if limited && (l.Model != "claude-opus-5-5" || !l.Reset.Equal(c.wantReset) || len(l.Quotas) != 0) {
				t.Errorf("limit = %+v, want claude-opus-5-5 until %v", l, c.wantReset)
			}
		})
	}
}
