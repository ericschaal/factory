package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestAuditBrief(t *testing.T) {
	const later = "# Audit widget\n\n" +
		"Read what merged on trunk from abc123 to def456: `git log --first-parent abc123..def456`.\n\n" +
		"Return at most 3 findings.\n"
	for _, c := range []struct {
		name string
		last LastAudit
		own  []beadtype.Bead
		want string
	}{
		{
			name: "first audit",
			want: "# Audit widget\n\n" +
				"This is the first audit. Read the last 50 merges on trunk, up to def456: `git log --first-parent -50 def456`.\n\n" +
				"Return at most 3 findings.\n",
		},
		{
			name: "later audit",
			last: LastAudit{Commit: "abc123"},
			want: later,
		},
		{
			name: "earlier proposals in input order",
			last: LastAudit{Commit: "abc123"},
			own: []beadtype.Bead{
				{ID: "widget-9", Status: "deferred", Title: "Remove unused helper"},
				{ID: "widget-2", Status: "closed", Title: "Check file errors"},
			},
			want: later + "\n## Proposals filed before\n\n" +
				"Do not propose these again unless the code shows they came back.\n\n" +
				"- widget-9 (deferred): Remove unused helper\n" +
				"- widget-2 (closed): Check file errors\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := AuditBrief("widget", "trunk", c.last, "def456", c.own); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
