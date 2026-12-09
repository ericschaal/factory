package dispatch

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// A shaped bead that names no risk joins the queue and is built; one that
// names a risk, or that refinement has not shaped yet, waits.
func TestE2EAutoQueue(t *testing.T) {
	h := newHarness(t, 2, false)
	shaped := func(title, name string, labels ...string) string {
		t.Helper()
		id := h.bead(title, name, "new content\n")
		run(t, h.repo, "bd", "update", id, "--design", "x.go. Out of scope: y.")
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: []string{beads.StageImplement},
			Add: append([]string{beads.Ready}, labels...)}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	plain := shaped("No risk", "plain.txt", pipeline.Refined)
	risky := shaped("A risk", "risky.txt", pipeline.Refined, beadtype.RiskLabel("security"))
	raw := shaped("Not shaped yet", "raw.txt")

	h.until("the shaped bead queued", 5, func() bool { return len(h.beadEvents(plain, events.BeadQueued)) == 1 })
	if b := h.show(plain); b.Has(beads.Ready) || b.Status == "deferred" {
		t.Errorf("queued bead: %s %v", b.Status, b.Labels)
	}
	if c := count(h.records(plain), func(r runrec.Doc) bool { return r.Mode == "queue" }); c != 1 {
		t.Errorf("%d queue records, want 1", c)
	}
	h.until("the queued bead built", 10, func() bool { return h.show(plain).Stage() != beads.StageImplement })
	for _, id := range []string{risky, raw} {
		if b := h.show(id); b.Stage() != "" || len(h.beadEvents(id, events.BeadQueued)) != 0 {
			t.Errorf("%s joined the queue: %v", id, b.Labels)
		}
	}
}
