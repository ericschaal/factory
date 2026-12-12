package agent

// reviews reports whether a run of s starts with the provider's built-in
// code review: a resume has its report already, in its session.
func reviews(s Spec) bool { return s.Review != "" && !s.Resume }

// resumesReview reports whether a run of s resumes a review run, whose
// session is the skill's only once the built-in review has reported.
func resumesReview(s Spec) bool { return s.Review != "" && s.Resume }
