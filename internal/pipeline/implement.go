package pipeline

import (
	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
)

// Why a bead is at stage:changes, read from the record that sent it there.
const (
	ChangesReview = "review" // the review asked for changes
	ChangesCI     = "ci"     // a check failed at the PR head
	ChangesUpdate = "update" // the PR conflicts with the base branch
)

// ChangesRun is the model and session of a changes run: the author's model,
// in the author's session when ResumeSession allows it. When the author's
// provider is paused, or its record has no model pinned to a provider, the
// run starts in a fresh session on ImplementModel's pick; ok is false when
// that finds every model paused.
func ChangesRun(v View, m config.Models) (model, session string, ok bool) {
	if a := v.State.Author; a != nil {
		if p, id := agent.Split(a.Model); p != "" && id != "" && !v.Paused[p] {
			return a.Model, ResumeSession(v.State, a.Model), true
		}
	}
	model, ok = ImplementModel(v, m)
	return model, "", ok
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
