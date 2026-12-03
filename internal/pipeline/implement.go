package pipeline

import "github.com/ericschaal/factory/internal/agent"

// Why a bead is at stage:changes, read from the record that sent it there.
const (
	ChangesReview = "review" // the review asked for changes
	ChangesCI     = "ci"     // a check failed at the PR head
	ChangesUpdate = "update" // the PR conflicts with the base branch
)

// ChangesRun is the model and session of a changes run: the author's model,
// in the author's session when ResumeSession allows it. A record with no
// model, or one written before models were pinned to a provider, gives
// fallback in a fresh session.
func ChangesRun(s State, fallback string) (model, session string) {
	a := s.Author
	if a == nil || a.Model == "" || a.Model == "none" {
		return fallback, ""
	}
	model = a.Model
	if p, id := agent.Split(model); p == "" || id == "" {
		model = fallback
	}
	return model, ResumeSession(s, model)
}

// ResumeSession is the author's session a changes run on model resumes, ""
// for a fresh one. A session belongs to its provider, so it is resumed only
// when the author's recorded model has model's provider. And only a session
// the dispatcher briefed (a typed record) is resumed: an older one was told
// to push, open PRs and write bd itself.
func ResumeSession(s State, model string) string {
	if s.Author == nil {
		return ""
	}
	recorded, _ := agent.Split(s.Author.Model)
	if p, _ := agent.Split(model); recorded == "" || recorded != p {
		return ""
	}
	return s.Author.Session
}
