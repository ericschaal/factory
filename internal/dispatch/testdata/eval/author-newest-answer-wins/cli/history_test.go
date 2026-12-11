package cli

import (
	"strings"
	"testing"
	"time"
)

func runs() []Run {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return []Run{
		{ID: "r1", Status: "ok", Started: at, Seconds: 3},
		{ID: "r2", Status: "failed", Started: at.Add(time.Hour), Seconds: 5},
		{ID: "r3", Status: "ok", Started: at.Add(2 * time.Hour), Seconds: 4},
	}
}

func TestHistoryStatus(t *testing.T) {
	out, err := History([]string{"--status", "ok"}, runs())
	if err != nil || strings.Contains(out, "r2") || !strings.HasPrefix(out, "r3") || !strings.Contains(out, "r1") {
		t.Errorf("History --status ok = %q, %v", out, err)
	}
}

func TestHistoryJSON(t *testing.T) {
	out, err := History([]string{"--json"}, runs())
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err != nil || len(lines) != 3 || !strings.HasPrefix(lines[0], `{"ID":"r3"`) {
		t.Errorf("History --json = %q, %v", out, err)
	}
}

func TestHistoryUnknownFlag(t *testing.T) {
	if _, err := History([]string{"--nope"}, runs()); err == nil {
		t.Error("an unknown flag was taken")
	}
}
