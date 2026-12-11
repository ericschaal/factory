package agent

// reviews reports whether a run of s starts with the provider's built-in
// code review: a resume has its report already, in its session.
func reviews(s Spec) bool { return s.Review != "" && !s.Resume }
