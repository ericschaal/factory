package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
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

// The dispatcher's queueing of a shaped bead waits for a change that holds
// it, and then leaves the bead the change sent back to Shaping (factory-958r).
func TestE2EAutoQueueWaitsForAChange(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "Queued while changed")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Queued while changed"]
	h.refine(id)
	if b := h.show(id); !pipeline.Queueable(b) {
		t.Fatalf("not queueable before the change: %v", b.Labels)
	}
	if err := h.overlapChange(id, func() error {
		_, err := h.d.queueBead(h.ctx, h.r, id, time.Now(), "shaped, with no risk: it joined the queue")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Stage() != "" || b.Has(pipeline.Refined) {
		t.Errorf("after the change: %v; want no stage and not refined", b.Labels)
	}
}

// The lead's Queue it on a Later bead refinement has not shaped: it goes
// to Shaping with the request on it, and once shaped it joins the queue on
// the next tick, past its turn; one that names a risk waits for Approve.
func TestE2EQueueBeforeShaped(t *testing.T) {
	h := newHarness(t, 0, false)
	board := BoardRepo(h.r)
	file := func(title string) string {
		t.Helper()
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: title, Type: "task", Description: "why", Priority: 2})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Later(h.ctx, h.r, id, ""); err != nil {
			t.Fatal(err)
		}
		return id
	}
	find := func(id string) pipeline.BoardBead {
		t.Helper()
		bs, err := readBeads(h.ctx, board)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bs {
			if b.ID == id {
				return b
			}
		}
		t.Fatalf("%s not on the board", id)
		return pipeline.BoardBead{}
	}
	column := func(id string) string {
		t.Helper()
		b := h.show(id)
		s, _, err := pipeline.LoadState(b)
		if err != nil {
			t.Fatal(err)
		}
		return pipeline.Column(b, s, false, time.Now())
	}
	shape := func(id string, labels ...string) {
		t.Helper()
		run(t, h.repo, "bd", "update", id, "--acceptance", "- [ ] ok", "--design", "x.go. Out of scope: y.")
		if err := h.bd.Update(h.ctx, id, "factory-refine", beads.Update{Add: append([]string{beads.Ready, pipeline.Refined, "size:s"}, labels...)}); err != nil {
			t.Fatal(err)
		}
	}
	plain, risky := file("No risk"), file("A risk")

	for _, id := range []string{plain, risky} {
		b := find(id)
		if b.Column != pipeline.ColLater || !b.CanQueue {
			t.Fatalf("%s not shaped, in Later: %+v; want Queue it", id, b)
		}
		if _, err := board.Queue(h.ctx, id, b.Seen); err != nil {
			t.Fatal(err)
		}
		if col := column(id); col != pipeline.ColShaping {
			t.Errorf("%s after Queue it: in %q, want %q", id, col, pipeline.ColShaping)
		}
		if x := h.show(id); x.Has(beads.SetAside) || x.Status != beads.StatusOpen || !x.Has(pipeline.QueueRequest) || x.Has(beads.Replan) || x.Stage() != "" {
			t.Errorf("%s after Queue it: %s %v; want open, with the request, nothing set aside", id, x.Status, x.Labels)
		}
	}
	h.tick()
	if x := h.show(plain); x.Stage() != "" {
		t.Fatalf("queued before refinement shaped it: %v", x.Labels)
	}

	shape(plain)
	shape(risky, beadtype.RiskLabel("security"))
	h.until("the shaped bead queued", 2, func() bool { return h.show(plain).Stage() == beads.StageImplement })
	if x := h.show(plain); x.Has(pipeline.QueueRequest) || len(h.beadEvents(plain, events.BeadQueued)) != 1 {
		t.Errorf("queued bead: %v; want the request off and one queued event", x.Labels)
	}
	if turns, err := loadTurns(h.ctx, h.r); err != nil || turns != (pipeline.Turns{}) {
		t.Errorf("turns %+v, %v; a requested bead takes no turn", turns, err)
	}
	h.tick()
	if col := column(risky); col != pipeline.ColNeedsYou || h.show(risky).Stage() != "" {
		t.Fatalf("shaped with a risk: in %q, %v; want Needs you", col, h.show(risky).Labels)
	}
	if _, err := Approve(h.ctx, h.r, risky, ""); err != nil {
		t.Fatal(err)
	}
	h.until("the approved bead queued", 2, func() bool { return h.show(risky).Stage() == beads.StageImplement })
	if x := h.show(risky); x.Has(pipeline.QueueRequest) {
		t.Errorf("queued bead keeps the request: %v", x.Labels)
	}
}

// Queue it on a Later bead that fell below the bar while still carrying ready,
// refined, and an earlier risk approval clears them so it lands in Shaping
// and refinement can shape it again.
func TestE2EQueueBelowBarLaterBead(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
		Title: "Short spec", Type: "task", Description: "why", Priority: 2,
		Acceptance: "- [ ] ok", Design: "x.go.", // missing Out of scope and size:*
		Labels: []string{beads.Ready, pipeline.Refined, beadtype.RiskLabel("security"), beadtype.ApprovedLabel("security")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Later(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatalf("Queue: %v", err)
	}
	b := h.show(id)
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if col := pipeline.Column(b, s, false, time.Now()); col != pipeline.ColShaping {
		t.Errorf("column = %q, want %q", col, pipeline.ColShaping)
	}
	if b.Status != beads.StatusOpen || !b.Has(pipeline.QueueRequest) ||
		b.Has(beads.SetAside) || b.Has(beads.Ready) || b.Has(pipeline.Refined) ||
		b.Has(beadtype.ApprovedLabel("security")) {
		t.Errorf("after Queue it: %s %v; want open with queue-request and ready/refined/approved/set-aside removed", b.Status, b.Labels)
	}
	all, err := h.bd.List(h.ctx, "open,deferred", "")
	if err != nil {
		t.Fatal(err)
	}
	backlog := pipeline.Backlog(all)
	if len(backlog) != 1 || backlog[0].ID != id {
		t.Errorf("backlog = %+v; want %s touchable by refinement", backlog, id)
	}
	h.tick()
	if n := len(h.beadEvents(id, events.QueueRefused)); n != 0 {
		t.Errorf("%d queue.refused events, want 0", n)
	}
	// Once refinement shapes it again, the cleared approval means its risk waits
	// for the lead's Approve rather than queueing unapproved.
	run(t, h.repo, "bd", "update", id, "--design", "x.go. Out of scope: y.")
	if err := h.bd.Update(h.ctx, id, "factory-refine", beads.Update{Add: []string{beads.Ready, pipeline.Refined, "size:s"}}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	b = h.show(id)
	if b.Stage() != "" {
		t.Fatalf("queued with unapproved risk: %v", b.Labels)
	}
	if col := pipeline.Column(b, s, false, time.Now()); col != pipeline.ColNeedsYou {
		t.Errorf("after shaping with risk: column = %q, want %q", col, pipeline.ColNeedsYou)
	}
}

// The lead's Queue it on a ready bead fresh from the planner, which
// refinement has not shaped: it waits in Shaping with the request on it,
// and joins the queue once refinement shapes it; a risk refinement adds
// waits for Approve.
func TestE2EQueueReadyBeforeShaped(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("p", "Plain"), readyBead("r", "Risky")}})
	if err != nil {
		t.Fatal(err)
	}
	plain, risky := ids["Plain"], ids["Risky"]
	for _, id := range []string{plain, risky} {
		out, err := Queue(h.ctx, h.r, id, "")
		if err != nil {
			t.Fatal(err)
		}
		if b := h.show(id); b.Stage() != "" || !b.Has(pipeline.QueueRequest) {
			t.Fatalf("%s after Queue it: %v (%q); want no stage and the request", id, b.Labels, out)
		}
	}
	h.tick()
	if b := h.show(plain); b.Stage() != "" {
		t.Fatalf("queued before refinement shaped it: %v", b.Labels)
	}
	for id, add := range map[string][]string{plain: {pipeline.Refined}, risky: {pipeline.Refined, beadtype.RiskLabel("security")}} {
		if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, beads.Update{Add: append([]string{beads.Ready}, add...)}); err != nil {
			t.Fatal(err)
		}
	}
	h.until("the shaped bead queued", 2, func() bool { return h.show(plain).Stage() == beads.StageImplement })
	h.tick()
	if b := h.show(risky); b.Stage() != "" || len(beadtype.Unapproved(b.Labels)) != 1 {
		t.Fatalf("shaped with a risk the lead had not seen: %v; want it waiting for Approve", b.Labels)
	}
	if _, err := Queue(h.ctx, h.r, risky, ""); err == nil || !strings.Contains(err.Error(), "approve") {
		t.Errorf("Queue it again on the shaped risky bead: %v; want it refused, pointing to Approve", err)
	}
	if b := h.show(risky); b.Stage() != "" {
		t.Fatalf("a second Queue it allowed a risk the lead had not seen: %v", b.Labels)
	}
	if _, err := Approve(h.ctx, h.r, risky, ""); err != nil {
		t.Fatal(err)
	}
	h.until("the approved bead queued", 2, func() bool { return h.show(risky).Stage() == beads.StageImplement })
}

// Not now on a requested bead refinement shaped with a risk the lead has
// not approved, then Queue it again: it goes back to refinement, and the
// risk still waits for Approve.
func TestE2EQueueParkedRiskyRequest(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("r", "Risky")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Risky"]
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, beads.Update{Add: []string{beads.Ready, pipeline.Refined, beadtype.RiskLabel("security")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Later(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Stage() != "" || !b.Has(pipeline.QueueRequest) || b.Has(pipeline.Refined) {
		t.Fatalf("queued again after Not now: %v; want a new request, back to refinement", b.Labels)
	}
	if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, beads.Update{Add: []string{pipeline.Refined}}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if b := h.show(id); b.Stage() != "" || len(beadtype.Unapproved(b.Labels)) != 1 {
		t.Errorf("shaped again: %v; want its risk waiting for Approve", b.Labels)
	}
}

// Not now read a requested bead before refinement shaped it with a risk,
// and wrote after: the bead loses that shape with the request, so Queue it
// again sends it back to refinement and the risk still waits for Approve.
func TestE2EParkRacesRefinement(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("r", "Risky")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Risky"]
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	read := h.show(id) // what Not now reads
	s, _, err := pipeline.LoadState(read)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, beads.Update{Add: []string{beads.Ready, pipeline.Refined, beadtype.RiskLabel("security")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := setAside(h.ctx, h.r, read, s, "The lead said not now."); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Has(pipeline.Refined) || b.Has(pipeline.QueueRequest) {
		t.Fatalf("parked: %v; want neither the shape nor the request", b.Labels)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Stage() != "" || !b.Has(pipeline.QueueRequest) {
		t.Fatalf("queued again: %v; want a new request, no stage", b.Labels)
	}
	if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, beads.Update{Add: []string{pipeline.Refined}}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if b := h.show(id); b.Stage() != "" || len(beadtype.Unapproved(b.Labels)) != 1 {
		t.Errorf("shaped again: %v; want its risk waiting for Approve", b.Labels)
	}
}

// refusedStore holds one bead, whose lookup fails with showErr when set, and
// counts the writes to it.
type refusedStore struct {
	beadStore
	bead    beads.Bead
	showErr error
	updates int
}

func (s *refusedStore) Show(context.Context, string) (*beads.Bead, error) {
	if s.showErr != nil {
		return nil, s.showErr
	}
	b := s.bead
	return &b, nil
}

func (s *refusedStore) Update(context.Context, string, string, beads.Update) error {
	s.updates++
	return nil
}

func (*refusedStore) KVGet(context.Context, string) (string, bool, error) { return "", false, nil }
func (*refusedStore) KVSet(context.Context, string, string) error         { return nil }

// A refusal is reported once a day while the event log remembers it, and on
// every tick, with the write error, while the log cannot be written.
func TestAutoQueueReportsRefusal(t *testing.T) {
	t.Parallel()
	short := beads.Bead{ID: "b-1", Type: "task", Status: beads.StatusOpen, AcceptanceCriteria: "- [ ] ok",
		Design: "x.go.", Labels: []string{beads.Ready, pipeline.Refined, "size:s"}}
	for _, refusal := range []struct {
		name    string
		showErr error
		reason  string
	}{
		{"below the bar", nil, "its design names nothing out of scope"},
		{"lookup failed", errors.New("bd show timed out"), "bd show timed out"},
	} {
		for _, writable := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, writable log %t", refusal.name, writable), func(t *testing.T) {
				t.Parallel()
				r := NewRepo(filepath.Join(t.TempDir(), "demo"), nil)
				eventLog := events.Path(r.Path)
				if !writable {
					if err := os.MkdirAll(eventLog, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				store := &refusedStore{bead: short, showErr: refusal.showErr}
				r.BD = store
				var out strings.Builder
				d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, nil, &fakeNotifier{}, &out)
				now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
				d.SetNow(func() time.Time { return now })

				const ticks = 2
				for range ticks {
					d.autoQueue(t.Context(), r, []beads.Bead{short})
				}

				if store.updates != 0 {
					t.Errorf("%d writes to the refused bead, want it left out of the queue", store.updates)
				}
				lines := strings.Split(strings.TrimSpace(out.String()), "\n")
				wantLines, want := 1, []string{"demo b-1", refusal.reason}
				if !writable {
					wantLines = ticks
					want = append(want, events.QueueRefused, eventLog, syscall.EISDIR.Error())
				}
				if len(lines) != wantLines {
					t.Errorf("%d messages, want %d: %q", len(lines), wantLines, lines)
				}
				for _, line := range lines {
					for _, w := range want {
						if !strings.Contains(line, w) {
							t.Errorf("message %q missing %q", line, w)
						}
					}
				}
				if !writable {
					return
				}
				evs, err := r.Log.Read()
				if err != nil {
					t.Fatal(err)
				}
				if len(evs) != 1 || evs[0].Bead != short.ID || evs[0].Event != events.QueueRefused || !strings.Contains(evs[0].Detail, refusal.reason) {
					t.Errorf("events %+v, want one refusal of %s", evs, short.ID)
				}
			})
		}
	}
}
