package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
)

// Not now and taking a bead back from the planner leave it in Later the
// same way: the same status and the same labels.
func TestE2ELaterHasOneEncoding(t *testing.T) {
	h := newHarness(t, 0, false)
	file := func(title string) string {
		t.Helper()
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: title, Type: "task", Description: "why", Priority: 2})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
			t.Fatal(err)
		}
		return id
	}
	notNow, takenBack := file("Not now"), file("Taken back")
	if _, err := Later(h.ctx, h.r, notNow, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReplan(h.ctx, h.r, takenBack, pipeline.Hash(h.show(takenBack)), nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := CancelReplan(h.ctx, h.r, takenBack); err != nil {
		t.Fatal(err)
	}
	a, b := h.show(notNow), h.show(takenBack)
	slices.Sort(a.Labels)
	slices.Sort(b.Labels)
	if a.Status != beads.StatusDeferred || !a.Has(beads.SetAside) || b.Status != a.Status || !slices.Equal(a.Labels, b.Labels) {
		t.Errorf("Not now: %s %v; taken back: %s %v; want both deferred and set aside, with the same labels", a.Status, a.Labels, b.Status, b.Labels)
	}
}

// A bead taken back before Later had one encoding (set-aside, still open,
// with the planner's questions it was sent with) is rewritten to Not now's
// encoding when the dispatcher starts, once.
func TestE2EMigrateLater(t *testing.T) {
	h := newHarness(t, 0, false)
	h.d.Interval = time.Hour
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Taken back long ago", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	asks := pipeline.State{V: pipeline.StateVersion, Planning: []contract.Question{{Proposal: "p", Ask: "a"}}, Answer: "A"}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beads.SetAside, pipeline.QueueRequest}, State: asks}); err != nil {
		t.Fatal(err)
	}
	h.start(func() bool { return h.show(id).Status == beads.StatusDeferred })
	b := h.show(id)
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != beads.StatusDeferred || !b.Has(beads.SetAside) || b.Has(pipeline.QueueRequest) || len(s.Planning) != 0 || s.Answer != "" {
		t.Fatalf("migrated: %s %v, %d questions; want deferred and set aside, without the request or the questions\n%s", b.Status, b.Labels, len(s.Planning), h.out.String())
	}
	if _, err := pipeline.Lifecycle(pipeline.LifecycleInput{Bead: *b, State: s}); err != nil {
		t.Errorf("migrated: %v", err)
	}
	const rewrote = "rewrote 1 beads set for later"
	ticked := time.Now().Add(time.Second)
	h.start(func() bool { return time.Now().After(ticked) })
	if after := h.show(id); pipeline.Hash(after) != pipeline.Hash(b) {
		t.Errorf("second start changed it: %s %v", after.Status, after.Labels)
	}
	if out := h.out.String(); strings.Count(out, rewrote) != 1 || strings.Contains(out, "rewriting beads set for later") {
		t.Errorf("want one rewrite at the first start and none at the second:\n%s", out)
	}
}

// A closed bead left with set-aside and no factory state loses only the
// label at the migration, and stays readable: no state is written for it.
func TestE2EMigrateLaterClosedWithoutState(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Closed while set aside", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beads.SetAside}}); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Close(h.ctx, id, "eric", "done"); err != nil {
		t.Fatal(err)
	}
	if n, err := migrateLater(h.ctx, h.r); err != nil || n != 1 {
		t.Fatalf("migrateLater = %d, %v; want 1 rewrite", n, err)
	}
	b := h.show(id)
	if b.Status != beads.StatusClosed || b.Has(beads.SetAside) {
		t.Fatalf("migrated: %s %v; want closed without set-aside", b.Status, b.Labels)
	}
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatalf("state after the migration: %v", err)
	}
	if _, err := pipeline.Lifecycle(pipeline.LifecycleInput{Bead: *b, State: s}); err != nil {
		t.Errorf("migrated: %v", err)
	}
}
