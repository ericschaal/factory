package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestJSONStoreRoundTrip(t *testing.T) {
	s := &JSONStore{Path: filepath.Join(t.TempDir(), "runs.jsonl")}
	want := Run{ID: "r-1", Status: "ok", Started: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Seconds: 5}
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("Load() = %+v, want [%+v]", got, want)
	}
}
