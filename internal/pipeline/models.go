package pipeline

import (
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
)

// allPaused is why a run waits when every model it may use is paused.
const allPaused = "every model for this run is at its provider's usage limit"

// PickModel picks the model a run starts on from list (pinned ids). It drops
// the models whose provider is paused, then those in avoid unless that would
// leave none, then takes the least recently started by lastStart: one never
// started first, ties in list order. ok is false when every model is paused.
func PickModel(list []string, paused map[string]bool, lastStart map[string]time.Time, avoid []string) (model string, ok bool) {
	up := slices.DeleteFunc(slices.Clone(list), func(m string) bool {
		p, _ := agent.Split(m)
		return paused[p]
	})
	if len(up) == 0 {
		return "", false
	}
	if rest := slices.DeleteFunc(slices.Clone(up), func(m string) bool { return slices.Contains(avoid, m) }); len(rest) > 0 {
		up = rest
	}
	best := up[0]
	for _, m := range up[1:] {
		if lastStart[m].Before(lastStart[best]) {
			best = m
		}
	}
	return best, true
}

// ImplementModel picks the implementer: the bead's model: label, else from
// implement_retry after a failed run or for a size:m bead, else from
// implement. ok is false when every model of the list is paused.
func ImplementModel(v View, m config.Models) (model string, ok bool) {
	if o := v.Bead.ModelOverride(); o != "" {
		return o, true
	}
	list := m.Implement
	if v.Bead.Has("size:m") || v.State.Failures > 0 {
		list = m.ImplementRetry
	}
	return PickModel(list, v.Paused, v.LastStart, nil)
}

// ReviewModel picks the reviewer from the review models, preferring one that
// did not write the bead's code. The author's model may still review it: the
// review always runs in a fresh session, which is what keeps it independent.
func ReviewModel(v View, m config.Models) (model string, ok bool) {
	list := m.Review
	if len(list) == 0 {
		list = config.DefaultRepo().Models.Review
	}
	return PickModel(list, v.Paused, v.LastStart, v.State.AuthorModels())
}
