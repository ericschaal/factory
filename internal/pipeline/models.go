package pipeline

import (
	"fmt"
	"slices"
	"time"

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

// ImplementModel picks the implementer: the bead's model: label, else from
// its tier's list. ok is false when every model of the list is paused.
func ImplementModel(v View, m config.Models) (model string, ok bool) {
	list := tierModels(v.Bead, m)
	if pin := v.Bead.ModelOverride(); pin != "" {
		list = []string{pin}
	}
	return PickModel(list, v.Paused, ModelHistory{LastStart: v.LastStart, Failed: v.State.FailedModel})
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

// ReviewModel picks the reviewer from the review models, preferring one that
// did not write the bead's code. The author's model may still review it: the
// review always runs in a fresh session, which is what keeps it independent.
func ReviewModel(v View, m config.Models) (model string, ok bool) {
	list := m.Review
	if len(list) == 0 {
		list = config.DefaultModels().Review
	}
	return PickModel(list, v.Paused, ModelHistory{
		LastStart: v.LastStart, Failed: v.State.FailedModel, Authors: v.State.AuthorModels(),
	})
}

// labelWithoutBackend asks the lead about a bead whose model: label no run
// can start on: it names no provider, one not in backends, or no model id.
// nil when the bead has no label or its label names a model on a backend.
func labelWithoutBackend(v View, backends map[string]bool) Action {
	model := v.Bead.ModelOverride()
	if model == "" {
		return nil
	}
	provider, id := agentrun.Split(model)
	if provider != "" && backends[provider] && id != "" {
		return nil
	}
	label := "model:" + model
	var why string
	switch {
	case provider == "":
		why = "it names no provider (provider:model), so no agent backend can run it"
	case !backends[provider]:
		why = fmt.Sprintf("its provider %q has no agent backend in this dispatcher", provider)
	default:
		why = "it names no model id after the provider (provider:model)"
	}
	return Escalate{Mode: runrec.ModeModel, Handoff: label + ": " + why,
		Question: &contract.Question{
			Proposal: "I'll run it on the repo's usual implement models once you remove its model label.",
			Ask:      "The bead asks for " + label + ", but " + why + ", so no run can start.",
			Options: []contract.Option{
				{Choice: "Remove the " + label + " label, then answer", Consequence: "the bead runs on the repo's implement models.", Lead: contract.LeadActs},
				{Choice: "Change the label to a model whose provider has a backend, then answer", Consequence: "the bead runs on that model.", Lead: contract.LeadActs},
			},
			Pick: "A", Why: "the configured models are known to start; the label is the only thing in the way."}}
}
