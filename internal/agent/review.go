package agent

import (
	"bytes"
	"errors"
	"os"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

// reviews reports whether a run of s starts with the provider's built-in
// code review: a resume has its report already, in its session.
func reviews(s Spec) bool { return s.Review != "" && !s.Resume }

// resumesReview reports whether a run of s resumes a review run, whose
// session is the skill's only once the built-in review has reported.
func resumesReview(s Spec) bool { return s.Review != "" && s.Resume }

// noReviewToResume is parse, for the resume of a review run: a resume that
// found no report from the built-in review, whose session it would have
// resumed, is a session not found, so the run starts over and reviews.
func noReviewToResume(parse func(string, *agentrun.Result, time.Time)) func(string, *agentrun.Result, time.Time) {
	return func(path string, r *agentrun.Result, now time.Time) {
		parse(path, r, now)
		if r.ExitCode == 0 || errors.Is(r.Err, agentrun.ErrSessionNotFound) {
			return
		}
		if b, err := os.ReadFile(path); err == nil && bytes.Contains(b, []byte(container.NoReviewToResume)) {
			r.Err = errors.Join(r.Err, agentrun.ErrSessionNotFound)
		}
	}
}
