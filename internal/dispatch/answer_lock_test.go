package dispatch

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/filelock"
)

func TestAnswerLockHonorsContext(t *testing.T) {
	r := NewRepo(t.TempDir(), nil)
	hold, err := filelock.Lock(filepath.Join(runsDir(r), "answers.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() { _, err := Answer(ctx, r, "demo-1", "yes"); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want cancellation", err)
		}
	case <-time.After(150 * time.Millisecond):
		t.Error("canceled Answer still waits for the file lock")
	}
}
