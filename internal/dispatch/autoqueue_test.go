package dispatch

import (
	"errors"
	"fmt"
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

	// The lead's Approve only approves the risk: the bead then joins the
	// queue on its turn, through the same door, and is allowed the risk.
	if _, err := Approve(h.ctx, h.r, raw, ""); err == nil {
		t.Error("approved a bead refinement has not shaped")
	}
	msg, err := Approve(h.ctx, h.r, risky, "stale")
	if !errors.Is(err, pipeline.ErrStale) {
		t.Errorf("approve of a stale view: %q, %v", msg, err)
	}
	if msg, err = Approve(h.ctx, h.r, risky, pipeline.Hash(h.show(risky))); err != nil {
		t.Fatal(err)
	}
	if b := h.show(risky); b.Stage() != "" || !b.Has(beadtype.ApprovedLabel("security")) {
		t.Errorf("after approve: %v; want approved, not queued yet (%s)", b.Labels, msg)
	}
	h.until("the approved bead queued", 5, func() bool { return len(h.beadEvents(risky, events.BeadQueued)) == 1 })
	if b := h.show(risky); !b.Has(beadtype.RiskLabel("security")) {
		t.Errorf("queued without its allowed risk: %v", b.Labels)
	}
	if len(h.beadEvents(risky, events.BeadApproved)) != 1 {
		t.Error("no approved event")
	}
}

// The queue's turns go to the levels in fair share and are kept between
// ticks: a P0 and a P4 both shaped, one slot, the P0 joins first, and the
// P4 next, though it was filed first.
func TestE2EQueueTurns(t *testing.T) {
	h := newHarness(t, 1, false)
	shaped := func(title, name string, prio int) string {
		t.Helper()
		id := h.bead(title, name, "new content\n")
		run(t, h.repo, "bd", "update", id, "--design", "x.go. Out of scope: y.", "--priority", fmt.Sprint(prio))
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: []string{beads.StageImplement},
			Add: []string{beads.Ready, pipeline.Refined}}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	p4 := shaped("Someday", "p4.txt", 4)
	p0 := shaped("Urgent", "p0.txt", 0)
	h.until("the P0 joined", 3, func() bool { return len(h.beadEvents(p0, events.BeadQueued)) == 1 })
	if len(h.beadEvents(p4, events.BeadQueued)) != 0 {
		t.Error("the P4 joined with the P0, past the queue's room")
	}
	turns, err := loadTurns(h.ctx, h.r)
	if err != nil || turns.Pass[0] != 1 {
		t.Errorf("turns kept: %+v, %v; want P0's pass moved on", turns, err)
	}
	h.until("the P4 joined", 10, func() bool { return len(h.beadEvents(p4, events.BeadQueued)) == 1 })
}

// A shaped bead short of the bar takes no turn and holds up no other: one
// filed first with nothing out of scope is refused, the next joins.
func TestE2EQueueSkipsRefused(t *testing.T) {
	h := newHarness(t, 1, false)
	shaped := func(title, name, design string) string {
		t.Helper()
		id := h.bead(title, name, "new content\n")
		run(t, h.repo, "bd", "update", id, "--design", design)
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: []string{beads.StageImplement},
			Add: []string{beads.Ready, pipeline.Refined}}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	bad := shaped("Short", "bad.txt", "x.go.")
	good := shaped("Fine", "good.txt", "x.go. Out of scope: y.")
	h.until("the good bead joined", 3, func() bool { return len(h.beadEvents(good, events.BeadQueued)) == 1 })
	if len(h.beadEvents(bad, events.QueueRefused)) != 1 || len(h.beadEvents(bad, events.BeadQueued)) != 0 {
		t.Errorf("the short bead: refused %d, queued %d; want refused once, not queued",
			len(h.beadEvents(bad, events.QueueRefused)), len(h.beadEvents(bad, events.BeadQueued)))
	}
}
