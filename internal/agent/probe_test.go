package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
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
			r, err := (&Claude{Bin: fakeClaude(t, c.log, c.code)}).Probe(context.Background(), "claude-opus-5-5")
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, want error %v", err, c.wantErr)
			}
			if r.Limit != c.wantLimit || !r.LimitReset.Equal(c.wantReset) {
				t.Errorf("limit %v until %v, want %v until %v", r.Limit, r.LimitReset, c.wantLimit, c.wantReset)
			}
		})
	}
}
