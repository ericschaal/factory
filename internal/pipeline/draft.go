package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Dispatchable reports whether the dispatcher works on the bead: its stage
// is in the pipeline and no planning conversation holds it. A draft waits
// for the lead's go even if it carries a stage.
func Dispatchable(b *beadtype.Bead) bool {
	return beadtype.InPipeline(b.Stage()) && b.DraftConversation() == ""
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
	// SettleDelete deletes a bead the conversation filed.
	SettleDelete
	// SettleUnmark takes the conversation's labels off the bead and leaves
	// it not ready: a bead that existed before it on discard, or one it
	// filed not ready on go.
	SettleUnmark
)

// SettleDraft is what the lead's answer does to b: go queues the
// conversation's drafts and keeps the beads it filed not ready; anything
// else deletes every bead it filed and only unmarks the ones it groomed, so
// a bead that existed before is never deleted. Queued work is not held by a
// conversation and is never touched.
func SettleDraft(b *beadtype.Bead, conversation string, goAhead bool) Settle {
	switch {
	case conversation == "" || b.DraftConversation() != conversation, b.Assignee != "", b.Status == "closed":
		return SettleSkip
	case goAhead && b.Has(beadtype.Draft):
		return SettleQueue
	case !goAhead && b.Has(beadtype.DraftFiled):
		return SettleDelete
	}
	return SettleUnmark
}

// DraftGate says how a planned bead is held in planning conversation conv
// ("" outside one): as a draft of draftOf ("" queues it at once), and whether
// the conversation filed it. existing is the bead a plan grooms, nil for a
// new one. Grooming never takes queued work out of the pipeline, and a bead
// the conversation filed stays its own when groomed again.
func DraftGate(conv string, existing *beadtype.Bead) (draftOf string, filed bool) {
	switch {
	case conv == "":
		return "", existing == nil
	case existing == nil:
		return conv, true
	case existing.Stage() != "":
		return "", false
	}
	return conv, existing.DraftConversation() == conv && existing.Has(beadtype.DraftFiled)
}

// Answer is the lead's reply to the go question.
type Answer int

const (
	// NoAnswer leaves the drafts; the next factory plan asks again.
	NoAnswer Answer = iota
	// Go queues them all.
	Go
	// Discard discards them all.
	Discard
)

// ReadAnswer reads the line the lead typed. A blank line is no answer, so a
// stray Enter never deletes the plan.
func ReadAnswer(line string) Answer {
	switch l := strings.TrimSpace(line); {
	case l == "":
		return NoAnswer
	case strings.EqualFold(l, "go"):
		return Go
	}
	return Discard
}
