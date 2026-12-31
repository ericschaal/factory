package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

// allPaused is why a run waits when every model it may use is paused.
const allPaused = "every model for this run is at a usage limit"

// ModelHistory describes prior runs relevant to a model pick. Only reviews
// need the authors and only retries need the failed model.
type ModelHistory struct {
	LastStart map[string]time.Time
	Authors   []string
	Failed    string
}

func (h ModelHistory) rank(model string) int {
	switch {
	case h.Failed != "" && agentrun.SameModel(h.Failed, model):
		return 2
	case slices.ContainsFunc(h.Authors, func(a string) bool { return agentrun.SameModel(a, model) }):
		return 1
	default:
		return 0
	}
}

// PickModel prefers a model that hasn't just failed, then an independent
// reviewer. Ties go to the least recently started, then list order.
func PickModel(list []string, paused map[string]config.Limit, history ModelHistory) (model string, ok bool) {
	var best int
	for _, m := range list {
		if PausedBy(paused, m) != "" {
			continue
		}
		rank := history.rank(m)
		earlier := rank == best && history.LastStart[m].Before(history.LastStart[model])
		if !ok || rank < best || earlier {
			model, best, ok = m, rank, true
		}
	}
	return model, ok
}

// PlanModel picks a live planner or explains how to choose another.
// live maps each known provider to whether it supports interactive sessions.
func PlanModel(list config.ModelList, override *string, paused map[string]config.Limit, live map[string]bool) (string, error) {
	id := list.First()
	if override != nil {
		id = *override
	}
	provider, _ := agentrun.Split(id)
	interactive, known := live[provider]
	if provider != "" && !known {
		return "", fmt.Errorf("unknown provider %q for %s", provider, id)
	}
	if err := agentrun.CheckModel(id); err != nil {
		return "", err
	}
	var reasons []string
	if !interactive {
		reasons = append(reasons, fmt.Sprintf("%s has no interactive session for %s", provider, id))
	}
	if scope := PausedBy(paused, id); scope != "" {
		reasons = append(reasons, fmt.Sprintf("%s is at the %s usage limit until %s", id, scope, paused[scope].Until.Format(time.RFC3339)))
	}
	if len(reasons) == 0 {
		return id, nil
	}
	reason := strings.Join(reasons, ". ")
	var commands []string
	for _, candidate := range list {
		p, _ := agentrun.Split(candidate)
		if live[p] && PausedBy(paused, candidate) == "" {
			if arg, err := syntax.Quote(candidate, syntax.LangBash); err == nil {
				commands = append(commands, "factory plan --model "+arg)
			}
		}
	}
	if len(commands) == 0 {
		return "", fmt.Errorf("%s. No model in models.plan is available for a live session", reason)
	}
	return "", fmt.Errorf("%s. Try:\n  %s", reason, strings.Join(commands, "\n  "))
}

// A stopped run can continue in either mode. Only a changes run may
// return to the author, and a failure calls for a fresh session.
func startImplement(v View, p Policy, mode string) Action {
	if a := invalidModelLabel(v, p.Backends); a != nil {
		return a
	}
	start := Start{Skill: runrec.SkillImplement, Mode: mode}
	if st := v.State.Stopped; st != nil && canResume(v, p, st.Model) {
		start.Model, start.Session = st.Model, st.Session
		return start
	}
	if a := v.State.Author; mode == contract.ModeChanges && a != nil && v.State.Failures == 0 && canResume(v, p, a.Model) {
		start.Model, start.Session = a.Model, a.Session
		return start
	}
	list := tierModels(v.Bead, p.Models)
	if pin := v.Bead.ModelOverride(); pin != "" {
		list = []string{pin}
	}
	model, ok := PickModel(list, v.Paused, ModelHistory{LastStart: v.LastStart, Failed: v.State.FailedModel})
	if !ok {
		return Wait{Reason: allPaused}
	}
	start.Model = model
	return start
}

// StoppedModel returns the model to name in the implementation brief when
// a session takes over work left by a stopped run.
func StoppedModel(newWorkspace bool, stopped *Stopped, session string) string {
	if newWorkspace || stopped == nil || (stopped.Session != "" && stopped.Session == session) {
		return ""
	}
	return strings.TrimSpace(stopped.Model)
}

// The lead's current pin or advanced tier takes precedence over session reuse.
func canResume(v View, p Policy, model string) bool {
	if modelProblem(model, p.Backends) != "" || PausedBy(v.Paused, model) != "" {
		return false
	}
	if pin := v.Bead.ModelOverride(); pin != "" {
		return pin == model
	}
	return !v.Bead.Has(beadtype.TierAdvanced) || slices.Contains(p.Models.ImplementAdvanced, model)
}

// tierModels are the implement models of b's tier: implement_advanced for a
// bead labelled tier:advanced, else implement.
func tierModels(b *beadtype.Bead, m config.Models) []string {
	if b.Has(beadtype.TierAdvanced) {
		return m.ImplementAdvanced
	}
	return m.Implement
}

// CanHandUp reports whether an implement run on model may hand b up to the
// advanced models: only when that changes the model the next run starts on.
// Not for a bead already advanced or pinned by a model: label, nor for a run
// already on an advanced model (which covers identical lists).
func CanHandUp(b *beadtype.Bead, m config.Models, model string) bool {
	return !b.Has(beadtype.TierAdvanced) && b.ModelOverride() == "" && !slices.Contains(m.ImplementAdvanced, model)
}

// reviewModel picks the reviewer from the review models, preferring one that
// did not write the bead's code. The author's model may still review it: the
// review always runs in a fresh session, which is what keeps it independent.
func reviewModel(v View, m config.Models) (model string, ok bool) {
	list := m.Review
	if len(list) == 0 {
		list = config.DefaultModels().Review
	}
	return PickModel(list, v.Paused, ModelHistory{
		LastStart: v.LastStart, Failed: v.State.FailedModel, Authors: v.State.AuthorModels(),
	})
}

func modelProblem(model string, backends map[string]bool) string {
	provider, id := agentrun.Split(model)
	switch {
	case provider == "":
		return "it names no provider (provider:model), so no agent backend can run it"
	case !backends[provider]:
		return fmt.Sprintf("its provider %q has no agent backend in this dispatcher", provider)
	case id == "":
		return "it names no model id after the provider (provider:model)"
	}
	if err := agentrun.CheckEffort(model); err != nil {
		return err.Error()
	}
	return ""
}

// An explicit pin must be corrected before starting on another model.
func invalidModelLabel(v View, backends map[string]bool) Action {
	model := v.Bead.ModelOverride()
	if model == "" {
		return nil
	}
	why := modelProblem(model, backends)
	if why == "" {
		return nil
	}
	label := "model:" + model
	return Escalate{Mode: runrec.ModeModel, Handoff: label + ": " + why,
		Question: &contract.Question{
			Proposal: "I'll run it on the repo's usual implement models once you remove its model label.",
			Ask:      "The bead asks for " + label + ", but " + why + ", so no run can start.",
			Options: []contract.Option{
				{Choice: "Remove the " + label + " label, then answer", Consequence: "the bead runs on the repo's implement models.", Lead: contract.LeadActs},
				{Choice: "Change the label to a supported model and effort, then answer", Consequence: "the bead runs on that model.", Lead: contract.LeadActs},
			},
			Pick: "A", Why: "the configured models are known to start; the label is the only thing in the way."}}
}
