package filelock

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTryLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "x.lock")
	if Held(path) {
		t.Fatal("Held before the file exists")
	}
	f, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if !Held(path) {
		t.Error("Held = false while locked")
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Errorf("second TryLock: err = %v, want ErrLocked", err)
	}
	f.Close()
	if Held(path) {
		t.Error("Held = true after release")
	}
	g, err := TryLock(path)
	if err != nil {
		t.Fatalf("TryLock after release: %v", err)
	}
	g.Close()
}

func TestLockWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	f, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		g, err := Lock(path)
		if err == nil {
			g.Close()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("second Lock returned (%v) while the first was held", err)
	case <-time.After(100 * time.Millisecond):
	}
	f.Close()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}
