package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/runrec"
)

// Why a bead is at stage:changes, read from the record that sent it there.
const (
	ChangesReview = "review" // the review asked for changes
	ChangesCI     = "ci"     // a check failed at the PR head
	ChangesUpdate = "update" // the PR conflicts with the base branch
)

// ChangesReason is why a changes run runs: the newest record that is not
// only about a run stopping or jobs being rerun. "" when no record says.
func ChangesReason(h *runrec.History) string {
	r := h.Latest(func(r *runrec.Record) bool {
		if r.Skill() != runrec.SkillDispatch {
			return r.Skill() == runrec.SkillReview || r.Skill() == runrec.SkillImplement
		}
		switch r.Mode() {
		case runrec.ModeCrash, runrec.ModeTimeout, runrec.ModeInterrupted, runrec.ModeRerun:
			return false
		}
		return true
	})
	switch {
	case r == nil:
		return ""
	case r.Skill() == runrec.SkillReview:
		return ChangesReview
	case r.Mode() == runrec.ModeCI:
		return ChangesCI
	case r.Mode() == runrec.ModeUpdate,
		r.Mode() == runrec.ModeMerge && strings.HasPrefix(r.Handoff(), "update from"): // an older text record
		return ChangesUpdate
	}
	return ""
}

// ResumeSession is the author's session a changes run resumes, "" for a
// fresh one. Only a session the dispatcher briefed (a typed record) is
// resumed: an older one was told to push, open PRs and write bd itself.
func ResumeSession(h *runrec.History) string {
	a := h.Author()
	if a == nil || a.Implement == nil {
		return ""
	}
	if s := a.Session(); s != "unknown" && s != "none" {
		return s
	}
	return ""
}
