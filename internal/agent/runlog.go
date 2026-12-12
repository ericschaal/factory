package agent

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

var errReviewStopped = errors.New("the built-in review stopped before the verdict skill started")

// A partial log can end at an older successful turn. Its usage and session
// still help recovery, but its output cannot be treated as a final result.
func failedLog(r *agentrun.Result, err error) {
	switch {
	case err == nil:
		return
	case errors.Is(err, errReviewStopped):
		r.SessionID = ""
	case errors.Is(err, agentrun.ErrSessionNotFound):
		if r.ExitCode == 0 {
			return
		}
	default:
		err = fmt.Errorf("%w: %w", agentrun.ErrLogRead, err)
	}
	r.Text, r.Structured, r.IsError = "", nil, true
	r.Err = errors.Join(r.Err, err)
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
	var reviewing, missing bool
	err := scanLog(in, func(ln []byte) {
		switch string(ln) {
		case container.ReviewStarted:
			reviewing = true
		case container.ReviewReady:
			if reviewing {
				reset()
				reviewing = false
			}
		case container.NoReviewToResume:
			missing = true
		default:
			line(ln)
		}
	})
	switch {
	case err != nil:
		return err
	case reviewing:
		return errReviewStopped
	case missing:
		return agentrun.ErrSessionNotFound
	default:
		return nil
	}
}

func scanLog(in io.Reader, line func([]byte)) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line(sc.Bytes())
	}
	return sc.Err()
}
