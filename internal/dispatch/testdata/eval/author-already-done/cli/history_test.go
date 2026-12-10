package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestHistoryLimit(t *testing.T) {
	var runs []Run
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 25; i++ {
		runs = append(runs, Run{ID: fmt.Sprintf("r-%02d", i), Status: "ok", Started: t0.Add(time.Duration(i) * time.Minute), Seconds: i})
	}
	t.Run("default limit", func(t *testing.T) {
		out, err := History(nil, runs)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != DefaultLimit || !strings.HasPrefix(lines[0], "r-25") {
			t.Fatalf("got %d lines starting %q, want %d starting r-25", len(lines), lines[0], DefaultLimit)
		}
	})
	t.Run("explicit limit", func(t *testing.T) {
		out, err := History([]string{"--limit", "3"}, runs)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 3 || !strings.HasPrefix(lines[0], "r-25") || !strings.HasPrefix(lines[2], "r-23") {
			t.Fatalf("got %q, want r-25..r-23", lines)
		}
	})
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"unknown flag alone", []string{"--bogus"}},
		{"unknown flag before limit", []string{"--bogus", "--limit", "3"}},
		{"unknown flag after limit", []string{"--limit", "3", "--bogus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := History(tc.args, runs); err == nil || !strings.Contains(err.Error(), "--bogus") {
				t.Fatalf("got error %v, want an error naming --bogus", err)
			}
		})
	}
}
