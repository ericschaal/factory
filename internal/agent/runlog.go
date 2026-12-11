package agent

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/ericschaal/factory/internal/agentrun"
)

// A partial log can end at an older successful turn. Its usage and session
// still help recovery, but its output cannot be treated as a final result.
func failedLog(r *agentrun.Result, err error) {
	if err != nil {
		r.Text, r.Structured, r.IsError = "", nil, true
		r.Err = errors.Join(r.Err, fmt.Errorf("%w: %w", agentrun.ErrLogRead, err))
	}
}

func openRunLog(path string) (*os.File, int64, error) {
	attempt, err := readAttempt(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, 0, err
	}
	f, err := os.Open(path)
	return f, attempt.Start, err
}

func scanRunLog(in io.Reader, offset int64, line func([]byte), reset func()) error {
	if offset > 0 {
		earlier := &io.LimitedReader{R: in, N: offset}
		err := scanLog(earlier, line)
		if errors.Is(err, bufio.ErrTooLong) {
			// Usage from the earlier log may be incomplete, but its records
			// cannot invalidate output past the trusted attempt offset.
			_, err = io.Copy(io.Discard, earlier)
		}
		if err != nil {
			return err
		}
		if earlier.N != 0 {
			return io.ErrUnexpectedEOF
		}
		reset()
	}
	return scanLog(in, line)
}

func scanLog(in io.Reader, line func([]byte)) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line(sc.Bytes())
	}
	return sc.Err()
}
