package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
)

// Why a bead is at stage:changes, read from the record that sent it there.
const (
	ChangesReview = "review" // the review asked for changes
	ChangesCI     = "ci"     // a check failed at the PR head
	ChangesUpdate = "update" // the PR conflicts with the base branch
)

// ChangesRun is the model and session of a changes run: a stopped run's,
// when resumable allows it; else the author's model,
// in the author's session when ResumeSession allows it. When the author's
// provider is paused or has no backend, its record has no model pinned to
// a provider, or the bead was handed up to the advanced models since it
// wrote, the run starts in a fresh session on ImplementModel's pick; ok is
// false when that finds every model paused.
func ChangesRun(v View, p Policy) (model, session string, ok bool) {
	if st := resumable(v, p.Backends); st != nil {
		return st.Model, st.Session, true
	}
	if a := v.State.Author; a != nil && !outTiered(v, p, a.Model) {
		if prov, id := agent.Split(a.Model); prov != "" && id != "" && !v.Paused[prov] && p.Backends[prov] {
			return a.Model, ResumeSession(v.State, a.Model), true
		}
	}
	model, ok = ImplementModel(v, p.Models)
	return model, "", ok
}

// outTiered reports whether model, the author's, is below the bead's tier:
// the bead is advanced, not pinned, and model is not an advanced one.
func outTiered(v View, p Policy, model string) bool {
	return v.Bead.Has(beads.TierAdvanced) && v.Bead.ModelOverride() == "" && !slices.Contains(p.Models.ImplementAdvanced, model)
}

// resumable is the stopped implement run the next one resumes, nil for a
// fresh run: its provider must be up and have a backend, and a model: label
// the lead set since must not name another model.
func resumable(v View, backends map[string]bool) *Stopped {
	st := v.State.Stopped
	if st == nil {
		return nil
	}
	if p, id := agent.Split(st.Model); p == "" || id == "" || v.Paused[p] || !backends[p] {
		return nil
	}
	if o := v.Bead.ModelOverride(); o != "" && o != st.Model {
		return nil
	}
	return st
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
