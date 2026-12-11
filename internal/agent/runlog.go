package agent

import (
	"errors"
	"fmt"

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
