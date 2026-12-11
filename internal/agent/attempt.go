package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// A run's log includes its earlier attempts for review and usage accounting.
// This record marks which part came from the process that owns the run now.
type runAttempt struct {
	Start    int64 `json:"start"`
	Complete bool  `json:"complete,omitempty"`
	Killed   bool  `json:"killed,omitempty"`
	ExitCode int   `json:"exit_code,omitempty"`
}

func attemptPath(logPath string) string { return logPath + ".attempt.json" }

func readAttempt(path string) (runAttempt, error) {
	var attempt runAttempt
	b, err := os.ReadFile(attemptPath(path))
	if err != nil {
		return attempt, err
	}
	if err := json.Unmarshal(b, &attempt); err != nil {
		return attempt, fmt.Errorf("decode attempt record: %w", err)
	}
	if attempt.Start < 0 {
		return attempt, fmt.Errorf("attempt record has negative log offset %d", attempt.Start)
	}
	return attempt, nil
}

func (a runAttempt) save(logPath string) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return writeRunFile(attemptPath(logPath), b)
}

// RecoverResult returns the output of the last attempt only after the
// supervising process recorded its exit. Older runs have no attempt record.
func RecoverResult(b Backend, logPath string, now time.Time) agentrun.Result {
	res := b.Parse(logPath, now)
	attempt, err := readAttempt(logPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return res
	case err != nil:
		failedLog(&res, err)
	case !attempt.Complete:
		res.Text, res.Structured = "", nil
	default:
		res.Killed, res.ExitCode = attempt.Killed, attempt.ExitCode
	}
	return res
}

func writeRunFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".factory-run-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
