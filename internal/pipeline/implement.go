package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// DecideImplement turns a checked implement result at stage, with the bead's
// state s, into the action to take on the bead and the handoff line for its
// run record. held is what GuardWorkflows held back of the run's change: a
// done result with any goes to the lead, with nothing pushed. A second
// reshape of the same bead escalates to the lead naming both reasons instead
// of looping back to refinement.
func DecideImplement(stage string, s State, out contract.Implement, held []string) (Action, string) {
	switch out.Outcome.Kind {
	case contract.OutcomeDone:
		if len(held) > 0 {
			return Escalate{Question: WorkflowQuestion(held)}, "not pushed: the change touches .github/"
		}
		return Move{From: stage, To: beadtype.StageCI}, strings.TrimSpace(out.Summary)
	case contract.OutcomeFlaky:
		handoff := "flaky"
		if out.Outcome.Flaky != nil {
			handoff = "flaky: " + strings.Join(out.Outcome.Flaky.Checks, ", ") + ": " + out.Outcome.Flaky.Evidence
		}
		return Move{From: stage, To: beadtype.StageCI}, handoff
	case contract.OutcomeEscalate:
		handoff := "escalated"
		if out.Outcome.Question != nil {
			handoff = "escalated: " + out.Outcome.Question.Proposal
		}
		return Escalate{Question: out.Outcome.Question}, handoff
	case contract.OutcomeAdvanced:
		return HandUp{Stage: stage}, "handed up to the advanced models: " + out.Outcome.Advanced
	case contract.OutcomeReshape:
		reason := strings.TrimSpace(out.Outcome.Reshape)
		if prev := strings.TrimSpace(s.Reshaped); prev != "" {
			return Escalate{Question: ReshapeQuestion(prev, reason)}, "sent back to refinement a second time: " + reason
		}
		return Reshape{Stage: stage, Reason: reason}, "sent back to refinement: " + reason
	case contract.OutcomeAlreadyDone:
		ev := strings.TrimSpace(out.Outcome.AlreadyDone)
		return Close{Reason: AlreadyDoneReason(ev), Detail: ClosedAlreadyDone}, "already on the base branch: " + ev
	case contract.OutcomeCannotReproduce:
		tried := strings.TrimSpace(out.Outcome.CannotReproduce)
		return Close{Reason: CannotReproduceReason(tried), Detail: ClosedCannotReproduce}, "cannot reproduce: " + tried
	default:
		return Move{From: stage, To: beadtype.StageCI}, strings.TrimSpace(out.Summary)
	}
}

// ReshapeQuestion asks the lead when an implement run sends a bead back to
// refinement a second time, naming both reasons so the bead cannot loop.
func ReshapeQuestion(first, second string) *contract.Question {
	return &contract.Question{
		Proposal: "The implementer sent this back to refinement twice because the spec didn't fit. Reply with what it should build, or drop it.",
		Ask:      fmt.Sprintf("The implementer sent this bead back to refinement twice:\n1. %s\n2. %s", first, second),
		Options: []contract.Option{
			{Choice: "Reply with what to build or update the spec, then answer", Consequence: "the implementer tries again following your words.", Lead: contract.LeadActs},
			{Choice: "Drop this bead", Consequence: "the bead closes so you can re-plan it when ready.", Then: contract.ThenClose},
		},
		Pick: "A",
		Why:  "two rounds of refinement did not produce a spec that fits the code, so your input is needed before trying again.",
	}
}

// ReshapeRefused is what an implement run's reshape does when the move
// table refuses it (why), say for a marker put on the bead during the run:
// it goes to the lead, with the run's reason and the refusal.
func ReshapeRefused(reason string, why error) (Escalate, string) {
	return Escalate{Question: &contract.Question{
		Proposal: "The implementer sent this back to refinement, but the bead cannot go back to Shaping as it stands. Fix the bead, then answer, or drop it.",
		Ask:      fmt.Sprintf("The implementer sent this bead back to refinement:\n%s\n\nIt could not go: %v", reason, why),
		Options: []contract.Option{
			{Choice: "Fix the bead's labels or spec, then answer", Consequence: "the implementer tries again following your words.", Lead: contract.LeadActs},
			{Choice: "Drop this bead", Consequence: "the bead closes so you can re-plan it when ready.", Then: contract.ThenClose},
		},
		Pick: "A",
		Why:  "something changed on the bead while it was being built, and only you know which of the two stands.",
	}}, "sent back to refinement, refused: " + reason
}

// Why a bead is at stage:changes, read from the record that sent it there.
const (
	ChangesReview = "review" // the review asked for changes
	ChangesCI     = "ci"     // a check failed at the PR head
	ChangesUpdate = "update" // the PR conflicts with the base branch
)

// ChangesRun prefers the stopped run, then the author, then a fresh pick.
func ChangesRun(v View, p Policy) (model, session string, ok bool) {
	if st := v.State.Stopped; st != nil && canResume(v, p, st.Model) {
		return st.Model, st.Session, true
	}
	if a := v.State.Author; a != nil && v.State.Failures == 0 && canResume(v, p, a.Model) {
		return a.Model, ResumeSession(v.State, a.Model), true
	}
	model, ok = ImplementModel(v, p.Models)
	return model, "", ok
}

// The lead's current pin or advanced tier takes precedence over session reuse.
func canResume(v View, p Policy, model string) bool {
	provider, id := agentrun.Split(model)
	if provider == "" || id == "" {
		return false
	}
	if !p.Backends[provider] || PausedBy(v.Paused, model) != "" {
		return false
	}
	if pin := v.Bead.ModelOverride(); pin != "" {
		return pin == model
	}
	return !v.Bead.Has(beadtype.TierAdvanced) || slices.Contains(p.Models.ImplementAdvanced, model)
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
