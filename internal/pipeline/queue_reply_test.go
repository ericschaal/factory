package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestQueueReplies(t *testing.T) {
	t.Parallel()

	queued := func(b *beadtype.Bead) string { return QueuedReply(b, beadtype.StageImplement) }
	approved := func(b *beadtype.Bead) string { return ApprovedReply(b.ID, b) }
	for _, tc := range []struct {
		name   string
		reply  func(*beadtype.Bead) string
		labels []string
		want   string
	}{
		{
			name:  "request sent to shaping",
			reply: QueueRequestReply,
			want:  "t-1 goes to be shaped: Add a page.\nIt joins the queue once refinement has shaped it; a risk it names waits for your Approve.",
		},
		{
			name:   "queued with no risk",
			reply:  queued,
			labels: []string{beadtype.Ready},
			want:   "t-1 queued: Add a page, at stage:implement.",
		},
		{
			name:  "queued at another stage",
			reply: func(b *beadtype.Bead) string { return QueuedReply(b, beadtype.StageCI) },
			want:  "t-1 queued: Add a page, at stage:ci.",
		},
		{
			name:   "queued with one risk",
			reply:  queued,
			labels: []string{"risk:dependency"},
			want:   "t-1 queued: Add a page, at stage:implement.\nAllowed: it adds or upgrades a dependency.",
		},
		{
			name:   "queued with several risks, in the order of beadtype.Risks",
			reply:  queued,
			labels: []string{"risk:deletes-data", "risk:dependency", "risk:stored-data"},
			want: "t-1 queued: Add a page, at stage:implement.\n" +
				"Allowed: it changes or migrates stored data; it adds or upgrades a dependency; it deletes data.",
		},
		{
			name:   "approved with one risk",
			reply:  approved,
			labels: []string{"risk:dependency"},
			want:   "t-1 approved: Add a page.\nAllowed: it adds or upgrades a dependency.\nIt joins the queue on its turn.",
		},
		{
			name:   "approved with several risks, in the order of beadtype.Risks",
			reply:  approved,
			labels: []string{"risk:deletes-data", "risk:dependency"},
			want:   "t-1 approved: Add a page.\nAllowed: it adds or upgrades a dependency; it deletes data.\nIt joins the queue on its turn.",
		},
		{
			name:   "approved by a shortened id",
			reply:  func(b *beadtype.Bead) string { return ApprovedReply("1", b) },
			labels: []string{"risk:dependency"},
			want:   "1 approved: Add a page.\nAllowed: it adds or upgrades a dependency.\nIt joins the queue on its turn.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.reply(&beadtype.Bead{ID: "t-1", Title: "Add a page", Labels: tc.labels}); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
