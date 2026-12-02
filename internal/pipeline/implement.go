package pipeline

// Why a bead is at stage:changes, read from the record that sent it there.
const (
	ChangesReview = "review" // the review asked for changes
	ChangesCI     = "ci"     // a check failed at the PR head
	ChangesUpdate = "update" // the PR conflicts with the base branch
)

// ResumeSession is the author's session a changes run resumes, "" for a
// fresh one. Only a session the dispatcher briefed (a typed record) is
// resumed: an older one was told to push, open PRs and write bd itself.
func ResumeSession(s State) string {
	if s.Author == nil {
		return ""
	}
	return s.Author.Session
}
