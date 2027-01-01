package pipeline

import (
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// QueueRequestReply tells the lead that bead b, which they queued, goes to be
// shaped first.
func QueueRequestReply(b *beadtype.Bead) string {
	return fmt.Sprintf("%s goes to be shaped: %s.\nIt joins the queue once refinement has shaped it; a risk it names waits for your Approve.", b.ID, b.Title)
}

// QueuedReply tells the lead that bead b was queued at stage, with the risks
// that allows.
func QueuedReply(b *beadtype.Bead, stage string) string {
	return fmt.Sprintf("%s queued: %s, at %s.", b.ID, b.Title, stage) + allowedRisks(b.Labels)
}

// ApprovedReply tells the lead that the risks bead b names are approved. It
// names the bead by id, as the lead gave it: bd also takes a shortened one.
func ApprovedReply(id string, b *beadtype.Bead) string {
	return fmt.Sprintf("%s approved: %s.", id, b.Title) + allowedRisks(b.Labels) + "\nIt joins the queue on its turn."
}

// allowedRisks is the line, after a line break, that lists the risks labels
// carry as allowed; "" for none.
func allowedRisks(labels []string) string {
	risks := beadtype.RiskWords(labels)
	if len(risks) == 0 {
		return ""
	}
	return "\nAllowed: it " + strings.Join(risks, "; it ") + "."
}
