package pipeline

import (
	"slices"

	"github.com/ericschaal/factory/internal/beads"
)

// Stages are the stage labels the dispatcher moves beads through.
var Stages = []string{beads.StageImplement, beads.StageCI, beads.StageReview, beads.StageChanges, beads.StageMerge}

// InPipeline reports whether the dispatcher works on the bead: it has a
// pipeline stage and is not a draft. A draft waits for the lead's go even if
// it carries a stage.
func InPipeline(b *beads.Bead) bool {
	return slices.Contains(Stages, b.Stage()) && !b.Has(beads.Draft)
}

// ---- drafts ----

// Settle is what the lead's answer to a planning conversation does to one
// bead.
type Settle int

const (
	// SettleSkip leaves the bead alone: it is not a draft of that
	// conversation, or a run holds it.
	SettleSkip Settle = iota
	// SettleQueue gives the draft its stage, in one guarded write.
	SettleQueue
	// SettleDelete deletes a draft the conversation filed.
	SettleDelete
	// SettleUnmark takes the draft labels off a bead that existed before the
	// conversation, so it is back to not ready.
	SettleUnmark
)

// SettleDraft is what the lead's answer does to b: go queues the
// conversation's drafts; anything else deletes the ones it filed and only
// unmarks the ones it groomed, so a bead that existed before is never
// deleted. Queued work is not a draft and is never touched.
func SettleDraft(b *beads.Bead, conversation string, goAhead bool) Settle {
	switch {
	case conversation == "" || b.DraftConversation() != conversation, b.Assignee != "", b.Status == "closed":
		return SettleSkip
	case goAhead:
		return SettleQueue
	case b.Has(beads.DraftFiled):
		return SettleDelete
	}
	return SettleUnmark
}
