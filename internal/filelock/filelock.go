// Package filelock holds advisory flock locks on files. A lock is held while
// the returned file stays open; locks on separate descriptors conflict even
// within one process.
package filelock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrLocked is TryLock's error when another descriptor holds the lock.
var ErrLocked = errors.New("locked by another holder")

// Lock takes an exclusive lock on path, creating it and its directory, and
// waits for another holder to release it.
func Lock(path string) (*os.File, error) {
	return lock(path, syscall.LOCK_EX)
}

// LockContext waits for an exclusive lock until ctx ends.
func LockContext(ctx context.Context, path string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	if err := wait(ctx, f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func wait(ctx context.Context, f *os.File) error {
	const retryInterval = 25 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retryInterval):
		}
	}
}

// TryLock takes an exclusive lock on path, creating it and its directory, or
// fails with ErrLocked when another holder has it.
func TryLock(path string) (*os.File, error) {
	f, err := lock(path, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, ErrLocked
	}
	return f, err
}

// Held reports whether another descriptor holds an exclusive lock on path.
// It only probes: a missing file is not held, and the file is left as it is.
func Held(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := flock(f, syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = flock(f, syscall.LOCK_UN)
	return false
}

func open(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

func lock(path string, how int) (*os.File, error) {
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	if err := flock(f, how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// flock retries when a signal interrupts the call.
func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
