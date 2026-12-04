package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// DecideImplement turns b's checked implement result into the action to take
// on the bead and the handoff line for its run record. changed is every path
// the branch changes since it left the base: a done result is handed on (a
// Move) only when PushHold lets the branch be pushed, else the lead is asked.
func DecideImplement(b *beadtype.Bead, out contract.Implement, changed []string) (Action, string) {
	stage := b.Stage()
	if out.Outcome == "done" {
		if hold := PushHold(b, changed); hold != nil {
			return *hold, hold.Handoff
		}
	}
	switch out.Outcome {
	case "flaky":
		handoff := "flaky"
		if out.Flaky != nil {
			handoff = "flaky: " + strings.Join(out.Flaky.Checks, ", ") + ": " + out.Flaky.Evidence
		}
		return Move{From: stage, To: beadtype.StageCI}, handoff
	case "escalate":
		handoff := "escalated"
		if out.Question != nil {
			handoff = "escalated: " + out.Question.Proposal
		}
		return Escalate{Question: out.Question}, handoff
	case contract.OutcomeAdvanced:
		return HandUp{Stage: stage}, "handed up to the advanced models: " + out.Advanced
	default:
		return Move{From: stage, To: beadtype.StageCI}, strings.TrimSpace(out.Summary)
	}
}

// PushHold asks the lead about a branch that must not be pushed as it is, nil
// when it may be: GitHub runs what is under .github/ with the repository's
// secrets as soon as the branch is pushed, so only a bead labelled
// beadtype.AreaCI may change it. changed is every path the branch changes.
func PushHold(b *beadtype.Bead, changed []string) *Escalate {
	if b.Has(beadtype.AreaCI) {
		return nil
	}
	var ci []string
	for _, p := range changed {
		if p == ".github" || strings.HasPrefix(p, ".github/") {
			ci = append(ci, p)
		}
	}
	if len(ci) == 0 {
		return nil
	}
	const show = 10
	files := strings.Join(ci[:min(len(ci), show)], ", ")
	if more := len(ci) - show; more > 0 {
		files += fmt.Sprintf(" and %d more", more)
	}
	return &Escalate{Handoff: "not pushed: the branch changes .github/ and the bead is not labelled " + beadtype.AreaCI + ": " + files,
		Question: &contract.Question{
			Proposal: "I'll have the next run take the changes to the CI files out of the branch, so the rest of the work can be pushed.",
			Ask: "The run changed files under .github/, which GitHub runs with the repository's secrets once the branch is pushed, and the bead is not labelled " +
				beadtype.AreaCI + ", so I did not push it. The files: " + files + ".",
			Options: []contract.Option{
				{Choice: "Take every change under .github/ out of the branch, and say in the result what was left out", Consequence: "the next run reverts them and the rest is pushed."},
				{Choice: "Read the changes in the bead's worktree, label the bead " + beadtype.AreaCI + ", then answer", Consequence: "the branch is pushed with them, and they run in CI with the repository's secrets.", Lead: contract.LeadActs},
			},
			Pick: "A", Why: "nothing a run wrote reaches the repository's secrets before you have read it."}}
}

// Why a bead is at stage:changes, read from the record that sent it there.
const (
	ChangesReview = "review" // the review asked for changes
	ChangesCI     = "ci"     // a check failed at the PR head
	ChangesUpdate = "update" // the PR conflicts with the base branch
)

// ChangesRun is the model and session of a changes run: a stopped run's,
// when resumable allows it; else the author's model,
// in the author's session when ResumeSession allows it. When the author's
// model is paused or its provider has no backend, its record has no model pinned to
// a provider, or the bead was handed up to the advanced models since it
// wrote, the run starts in a fresh session on ImplementModel's pick; ok is
// false when that finds every model paused.
func ChangesRun(v View, p Policy) (model, session string, ok bool) {
	if st := resumable(v, p.Backends); st != nil {
		return st.Model, st.Session, true
	}
	if a := v.State.Author; a != nil && !outTiered(v, p, a.Model) {
		if prov, id := agentrun.Split(a.Model); prov != "" && id != "" && PausedBy(v.Paused, a.Model) == "" && p.Backends[prov] {
			return a.Model, ResumeSession(v.State, a.Model), true
		}
	}
	model, ok = ImplementModel(v, p.Models)
	return model, "", ok
}

// outTiered reports whether model, the author's, is below the bead's tier:
// the bead is advanced, not pinned, and model is not an advanced one.
func outTiered(v View, p Policy, model string) bool {
	return v.Bead.Has(beadtype.TierAdvanced) && v.Bead.ModelOverride() == "" && !slices.Contains(p.Models.ImplementAdvanced, model)
}

// resumable is the stopped implement run the next one resumes, nil for a
// fresh run: its model must not be paused, its provider must have a backend, and a model: label
// the lead set since must not name another model.
func resumable(v View, backends map[string]bool) *Stopped {
	st := v.State.Stopped
	if st == nil {
		return nil
	}
	if p, id := agentrun.Split(st.Model); p == "" || id == "" || PausedBy(v.Paused, st.Model) != "" || !backends[p] {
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
	recorded, _ := agentrun.Split(s.Author.Model)
	if p, _ := agentrun.Split(model); recorded == "" || recorded != p {
		return ""
	}
	return s.Author.Session
}
