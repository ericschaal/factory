package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// csvOrJSON is a question the planner asks.
var csvOrJSON = contract.Question{Proposal: "I'll export CSV, so it opens in a sheet.", Ask: "CSV or JSON?",
	Options: []contract.Option{{Choice: "CSV", Consequence: "opens in a sheet"}, {Choice: "JSON", Consequence: "scripts read it"}},
	Pick:    "A", Why: "people asked for sheets."}

// asking is a bead filed for more planning, with the planner's question.
func asking(key, title string) contract.PlannedBead {
	b := readyBead(key, title)
	b.Ready, b.Questions = false, []contract.Question{csvOrJSON}
	return b
}

// The lead answers the planner's questions on the board; the bead waits
// marked for the planner, which nothing else may plan meanwhile, and the
// dispatcher's planner replans it, held to that bead. A replan that fails
// keeps the answers and says why.
func TestE2EReplan(t *testing.T) {
	h := newHarness(t, 2, false)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{asking("x", "Export run history"), asking("y", "Import run history")}})
	if err != nil {
		t.Fatal(err)
	}
	export, imp := ids["Export run history"], ids["Import run history"]
	if b := h.show(export); !strings.Contains(b.Description, "## Open questions") || b.Has(beads.Ready) {
		t.Fatalf("filed: %q, labels %v", b.Description, b.Labels)
	}
	board := BoardRepo(h.r)
	d, err := board.Bead(h.ctx, export, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Planning) != 1 || d.Planning[0].Ask != "CSV or JSON?" || d.Hash == "" || d.NotReplannable != "" {
		t.Fatalf("panel: %+v", d)
	}

	if _, err := RequestReplan(h.ctx, h.r, export, "stale", []pipeline.LeadAnswer{{Choice: "B"}}, ""); !errors.Is(err, pipeline.ErrStale) {
		t.Fatalf("a stale view: %v", err)
	}
	if _, err := RequestReplan(h.ctx, h.r, export, d.Hash, []pipeline.LeadAnswer{{Choice: "B"}}, "Keep it small."); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReplan(h.ctx, h.r, export, pipeline.Hash(h.show(export)), nil, "again"); err == nil || !strings.Contains(err.Error(), "replanning it already") {
		t.Fatalf("a second send: %v", err)
	}
	change := readyBead("x", "Export run history")
	change.ID = export
	raw, _ := json.Marshal(contract.Plan{Beads: []contract.PlannedBead{change}})
	if _, err := CheckPlan(h.ctx, h.r, raw); err == nil || !strings.Contains(err.Error(), "being replanned") {
		t.Fatalf("factory plan changed a bead being replanned: %v", err)
	}

	turns := 0
	var brief string
	h.be.script = func(s agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			if s.JSONSchema != PlanSchema {
				t.Errorf("a run that is not a replan: %q", s.Skill)
				return agentrun.Result{}
			}
			if !s.Resume {
				b, _ := os.ReadFile(strings.TrimPrefix(s.Prompt, "replan "))
				brief = string(b)
				if s.Skill != "plan-beads" || !strings.HasPrefix(s.Prompt, "replan ") {
					t.Errorf("skill %q, prompt %q", s.Skill, s.Prompt)
				}
			}
			turns++
			if turns == 1 { // rejected: it changes another bead too
				other := readyBead("y", "Import run history")
				other.ID = imp
				return result(contract.Plan{Beads: []contract.PlannedBead{change, other}})
			}
			ready := change
			ready.Description = "Export runs as JSON."
			return result(contract.Plan{Beads: []contract.PlannedBead{ready}, Notes: "JSON, as the lead chose."})
		}
	}
	h.tick()
	h.waitRefine()
	if turns != 2 {
		t.Errorf("%d turns, want 2 (one repair)", turns)
	}
	// An unattended planner is signed in as the live session is; a build
	// run to its own provider alone (TestSignIn).
	h.ws.mu.Lock()
	signedIn := h.ws.signedIn[planningWS(h.r)]
	h.ws.mu.Unlock()
	if want := PlannerSignIns(h.r, h.r.Config().Models.Plan[0]); !slices.Equal(signedIn, want) || len(want) == 0 {
		t.Errorf("the replan was signed in to %q, want %q", signedIn, want)
	}
	for _, want := range []string{"# Replan " + export, "CSV or JSON?", "B) JSON", "Keep it small."} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief lacks %q:\n%s", want, brief)
		}
	}
	b := h.show(export)
	s, _, _ := pipeline.LoadState(b)
	if !b.Has(beads.Ready) || b.Has(beads.Replan) || len(s.Planning) != 0 || s.Answer != "" || s.PlanRounds != 1 ||
		strings.Contains(b.Description, "## Open questions") || len(stages(b)) != 0 {
		t.Errorf("replanned: labels %v, state %+v, description %q", b.Labels, s, b.Description)
	}
	if o := h.show(imp); o.Has(beads.Ready) {
		t.Error("the rejected plan changed the other bead")
	}
	evs, _ := events.Read(events.Path(h.repo))
	var got []string
	for _, e := range evs {
		if strings.HasPrefix(e.Event, "replan.") && e.Bead == export {
			got = append(got, e.Event+" "+e.Detail)
		}
	}
	if len(got) != 3 || got[2] != events.ReplanEnded+" replanned" {
		t.Errorf("events %q", got)
	}

	t.Run("a replan that fails", func(t *testing.T) {
		d, _ := board.Bead(h.ctx, imp, nil)
		if _, err := RequestReplan(h.ctx, h.r, imp, d.Hash, []pipeline.LeadAnswer{{Choice: "ok"}}, ""); err != nil {
			t.Fatal(err)
		}
		h.be.script = func(agent.Spec) script {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result { return agentrun.Result{} }
		}
		h.tick()
		h.waitRefine()
		b := h.show(imp)
		s, _, _ := pipeline.LoadState(b)
		if b.Has(beads.Replan) || s.ReplanFailed == "" || !strings.Contains(s.Answer, "OK, as you recommend: CSV") || len(s.Planning) != 1 {
			t.Errorf("failed: labels %v, state %+v", b.Labels, s)
		}
		d, _ = board.Bead(h.ctx, imp, nil)
		if d.ReplanFailed == "" || d.NotReplannable != "" {
			t.Errorf("panel after the failure: %+v", d.BoardBead)
		}
		// Retry sends the kept answers again, unchanged.
		if _, err := RequestReplan(h.ctx, h.r, imp, d.Hash, nil, ""); err != nil {
			t.Fatal(err)
		}
		b = h.show(imp)
		s, _, _ = pipeline.LoadState(b)
		if !b.Has(beads.Replan) || s.ReplanFailed != "" || s.PlanRounds != 1 || strings.Count(s.Answer, "OK, as you recommend") != 1 {
			t.Errorf("retried: labels %v, state %+v", b.Labels, s)
		}
		if _, err := Queue(h.ctx, h.r, imp, ""); err == nil {
			t.Error("queued a bead the planner holds")
		}
		// The lead takes it back before the planner starts.
		if _, err := CancelReplan(h.ctx, h.r, imp); err != nil {
			t.Fatal(err)
		}
		if b := h.show(imp); b.Has(beads.Replan) {
			t.Error("still with the planner after taking it back")
		}
	})

	t.Run("an answer that sets it for later, then Plan it", func(t *testing.T) {
		later := asking("z", "Archive old runs")
		later.Questions = []contract.Question{{Proposal: "I'll archive runs older than a year.", Ask: "Archive now?",
			Options: []contract.Option{{Choice: "Now", Consequence: "smaller history"}, {Choice: "Not now", Consequence: "nothing changes", Then: contract.ThenPark}},
			Pick:    "A", Why: "the history is slow."}}
		ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{later}})
		if err != nil {
			t.Fatal(err)
		}
		id := ids["Archive old runs"]
		d, _ := board.Bead(h.ctx, id, nil)
		if _, err := RequestReplan(h.ctx, h.r, id, d.Hash, []pipeline.LeadAnswer{{Choice: "B"}}, ""); err != nil {
			t.Fatal(err)
		}
		b := h.show(id)
		s, _, _ := pipeline.LoadState(b)
		if b.Status != "deferred" || !b.Has(beads.SetAside) || b.Has(beads.Replan) || len(s.Planning) != 0 || s.PlanRounds != 0 {
			t.Fatalf("later: status %s, labels %v, state %+v", b.Status, b.Labels, s)
		}
		if pipeline.Owner(b, s) != pipeline.OwnerLater || pipeline.Sendable(b, s) {
			t.Errorf("set for later by the lead: owner %q, sendable %v", pipeline.Owner(b, s), pipeline.Sendable(b, s))
		}
		h.be.script = func(sp agent.Spec) script {
			t.Errorf("a run started for a bead in Later: %q", sp.Skill)
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result { return agentrun.Result{} }
		}
		h.tick()
		h.waitRefine()
		// Plan it: sent with nothing, which is no round of questions.
		if _, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(h.show(id)), nil, ""); err != nil {
			t.Fatal(err)
		}
		b = h.show(id)
		s, _, _ = pipeline.LoadState(b)
		if !b.Has(beads.Replan) || b.Has(beads.SetAside) || s.Answer != "" || s.PlanRounds != 0 {
			t.Errorf("sent to plan: labels %v, state %+v", b.Labels, s)
		}
		// The planner makes it ready, refinement shapes it, and the lead
		// queues it, deferred as it was.
		var brief string
		h.be.script = func(sp agent.Spec) script {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
				raw, _ := os.ReadFile(strings.TrimPrefix(sp.Prompt, "replan "))
				brief = string(raw)
				ready := readyBead("z", "Archive old runs")
				ready.ID = id
				return result(contract.Plan{Beads: []contract.PlannedBead{ready}, Notes: "the repo settles it"})
			}
		}
		h.tick()
		h.waitRefine()
		if !strings.HasPrefix(brief, "# Plan "+id) {
			t.Errorf("brief:\n%s", brief)
		}
		d, _ = board.Bead(h.ctx, id, nil)
		if !d.MeetsBar || d.Owner != pipeline.OwnerReady {
			t.Fatalf("planned from Later: %+v", d.BoardBead)
		}
		h.refine(id)
		if _, err := Queue(h.ctx, h.r, id, pipeline.Hash(h.show(id))); err != nil {
			t.Fatal(err)
		}
		if b := h.show(id); b.Status != "open" || b.Stage() != beads.StageImplement {
			t.Errorf("queued: status %s, labels %v", b.Status, b.Labels)
		}
	})

	t.Run("an answer that closes", func(t *testing.T) {
		done := asking("d", "Retry flaky checks")
		done.Questions = []contract.Question{{Proposal: "I'll close it: retries already exist.", Ask: "Close it?",
			Options: []contract.Option{{Choice: "Close it", Consequence: "nothing to build", Then: contract.ThenClose}, {Choice: "Keep it", Consequence: "plan it again"}},
			Pick:    "A", Why: "the code already retries."}}
		ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{done}})
		if err != nil {
			t.Fatal(err)
		}
		id := ids["Retry flaky checks"]
		d, err := board.Bead(h.ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		comments := func() []beads.Note {
			t.Helper()
			notes, err := h.bd.Comments(h.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return notes
		}
		answer := []pipeline.LeadAnswer{{Choice: "ok"}}
		before, original := h.show(id), comments()
		if _, err := RequestReplan(h.ctx, h.r, id, "stale", answer, ""); !errors.Is(err, pipeline.ErrStale) {
			t.Fatalf("stale close: got %v, want ErrStale", err)
		}
		if !reflect.DeepEqual(h.show(id), before) || !slices.Equal(comments(), original) {
			t.Fatal("stale close changed the bead or its comments")
		}

		if _, err := RequestReplan(h.ctx, h.r, id, d.Hash, answer, ""); err != nil {
			t.Fatal(err)
		}
		pending := h.show(id)
		if !pending.Has(beads.DropRequested) || pending.Has(beads.Replan) {
			t.Fatalf("closed by answer: labels %v", pending.Labels)
		}
		notes := comments()
		if len(notes) != len(original)+1 || !slices.ContainsFunc(notes, func(n beads.Note) bool {
			return n.Text == "The lead closed it: Close it"
		}) {
			t.Fatalf("closed by answer: comments %+v, want one new comment with the lead's reason", notes)
		}
		if _, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(pending), answer, ""); err != nil {
			t.Fatal(err)
		}
		if got := comments(); !slices.Equal(got, notes) {
			t.Errorf("repeated close: comments %+v, want %+v", got, notes)
		}
		h.tick()
		h.assertClosed(h.show(id))
		closed, err := board.Bead(h.ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if closed.Column != pipeline.ColDone || closed.PlanQuestion != nil || len(closed.Planning) != 0 {
			t.Errorf("after closing: column %q, signal %q, questions %d", closed.Column, closed.Signal, len(closed.Planning))
		}
	})

	t.Run("Not now on a bead filed by hand", func(t *testing.T) {
		id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Loose idea", Type: "task", Description: "rough", Priority: 3})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Later(h.ctx, h.r, id, pipeline.Hash(h.show(id))); err != nil {
			t.Fatal(err)
		}
		b := h.show(id)
		s, _, err := pipeline.LoadState(b)
		if err != nil || pipeline.Owner(b, s) != pipeline.OwnerLater {
			t.Errorf("set for later by hand: %v, owner %q", err, pipeline.Owner(b, s))
		}
	})
}

// Taking back from the planner a bead the lead had queued before it was
// shaped sets it aside without the request, so Queue it from Later asks
// for it again rather than saying it was asked already.
func TestE2ECancelReplanDropsQueueRequest(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Unready", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(h.show(id)), nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := CancelReplan(h.ctx, h.r, id); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); !b.Has(beads.SetAside) || b.Has(pipeline.QueueRequest) {
		t.Fatalf("taken back: %v; want set aside, without the request", b.Labels)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatalf("Queue it from Later after taking it back: %v", err)
	}
	if b := h.show(id); b.Has(beads.SetAside) || !b.Has(pipeline.QueueRequest) || b.Stage() != "" {
		t.Errorf("queued again: %v; want the request, out of Later", b.Labels)
	}
}

// A bead refinement defers while the lead's request waits on it lands in
// Later with the request cleared; Queue it from there sends it back to
// Shaping, requested again.
func TestE2EQueueAfterRefinementDefers(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Unready", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	cur := h.show(id)
	w, err := pipeline.RefineMove(cur, pipeline.State{}, contract.Move{ID: id, Action: "defer"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, refineUpdate(cur, w)); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Status != beads.StatusDeferred || b.Has(pipeline.QueueRequest) {
		t.Fatalf("deferred by refinement: %s %v", b.Status, b.Labels)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatalf("Queue it from Later after refinement deferred it: %v", err)
	}
	if b := h.show(id); b.Status != beads.StatusOpen || !b.Has(pipeline.QueueRequest) || b.Stage() != "" {
		t.Errorf("queued again: %s %v; want open, with the request", b.Status, b.Labels)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err == nil || !strings.Contains(err.Error(), "queued it already") {
		t.Errorf("a second Queue it in Shaping: %v; want the duplicate refused", err)
	}
}

// start runs the dispatcher until stop says so, or 20 seconds passed.
func (h *harness) start(stop func() bool) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(h.ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- h.d.Run(ctx) }()
	for deadline := time.Now().Add(20 * time.Second); !stop() && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if err := <-stopped; err != nil {
		h.t.Fatal(err)
	}
}

// A closed bead that still carries pending markers (sent to the planner,
// with the planner's questions) loses them when the dispatcher starts, once,
// and leaves the board's Needs you.
func TestE2EClearClosedLeftovers(t *testing.T) {
	h := newHarness(t, 0, false)
	h.d.Interval = time.Hour
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Closed while it asked", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	asks := pipeline.State{V: pipeline.StateVersion, Planning: []contract.Question{{Proposal: "p", Ask: "a"}}, Answer: "A"}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.RefineSent}, State: asks}); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Close(h.ctx, id, "eric", "not wanted"); err != nil {
		t.Fatal(err)
	}
	// One the dispatcher never wrote: it has no stored state to rewrite.
	bare, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Closed with a request", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, bare, "eric", beads.Update{Add: []string{pipeline.QueueRequest}}); err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Close(h.ctx, bare, "eric", "not wanted"); err != nil {
		t.Fatal(err)
	}
	column := func() string {
		t.Helper()
		bs, err := readBeads(h.ctx, BoardRepo(h.r))
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bs {
			if b.ID == id {
				return b.Column
			}
		}
		return ""
	}
	if col := column(); col != pipeline.ColNeedsYou {
		t.Fatalf("closed with leftovers: column %q, want %q", col, pipeline.ColNeedsYou)
	}
	legal := func() bool {
		b := h.show(id)
		s, _, err := pipeline.LoadState(b)
		if err != nil {
			return false
		}
		phase, err := pipeline.Lifecycle(pipeline.LifecycleInput{Bead: *b, State: s})
		return err == nil && phase == pipeline.LifecycleClosed
	}
	h.start(func() bool { return legal() && !h.show(bare).Has(pipeline.QueueRequest) })
	if b := h.show(bare); b.Has(pipeline.QueueRequest) {
		t.Errorf("swept: %v, want the request off", b.Labels)
	} else if _, stored, err := pipeline.LoadState(b); err != nil || stored {
		t.Errorf("swept a bead with no state: stored %v, %v; want it still without one", stored, err)
	}
	b := h.show(id)
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if !legal() || b.Status != beads.StatusClosed || b.CloseReason != "not wanted" || s.Answer != "A" {
		t.Fatalf("swept: %s (%q) %v, %d questions, answer %q; want it closed as it was, without the markers\n%s", b.Status, b.CloseReason, b.Labels, len(s.Planning), s.Answer, h.out.String())
	}
	if col := column(); col == pipeline.ColNeedsYou {
		t.Errorf("swept: still in %q", col)
	}
	// The sweep's write moves a bead's last update; its close date, which
	// pipeline.IdleGoals counts from, is read from the same list.
	closed, err := h.r.BD.List(h.ctx, beads.StatusClosed, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range closed {
		if c.ClosedAt.IsZero() || c.ClosedAt.After(c.UpdatedAt) {
			t.Errorf("%s: closed at %v, updated at %v; want the close dated, before the sweep's write", c.ID, c.ClosedAt, c.UpdatedAt)
		}
	}
	const cleared = "cleared 2 closed beads of their pending markers"
	ticked := time.Now().Add(time.Second)
	h.start(func() bool { return time.Now().After(ticked) })
	if after := h.show(id); pipeline.Hash(after) != pipeline.Hash(b) {
		t.Errorf("second start changed it: %s %v", after.Status, after.Labels)
	}
	if out := h.out.String(); strings.Count(out, cleared) != 1 {
		t.Errorf("want one sweep at the first start and none at the second:\n%s", out)
	}
}

// A replan the lead asked for on a ready bead in Later, before the table,
// kept it deferred and ready: taking it back still leaves it in Later.
func TestE2ECancelReplanOfReadyDeferredBead(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Sent from Later", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: beads.StatusDeferred, Add: []string{beads.Ready, beads.Replan}}); err != nil {
		t.Fatal(err)
	}
	if _, err := CancelReplan(h.ctx, h.r, id); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Status != beads.StatusDeferred || !b.Has(beads.SetAside) || b.Has(beads.Replan) {
		t.Errorf("taken back: %s %v; want deferred and set aside, off the planner", b.Status, b.Labels)
	}
}

// A replan refinement sent from Later fails and leaves the bead deferred:
// the lead's retry sends the kept answers again.
func TestE2ERetryReplanFailedInLater(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Deferred by refinement", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	kept := pipeline.State{V: pipeline.StateVersion, Answer: "Go with A."}
	if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, beads.Update{Status: beads.StatusDeferred, Add: []string{beads.Replan, pipeline.RefineSent}, State: kept}); err != nil {
		t.Fatal(err)
	}
	if err := h.d.replanFailed(h.ctx, h.r, id, "run-replan-1", h.r.Config().Models.Plan.First(), "the planner crashed"); err != nil {
		t.Fatal(err)
	}
	b := h.show(id)
	if s, _, err := pipeline.LoadState(b); err != nil || b.Status != beads.StatusDeferred || s.ReplanFailed == "" {
		t.Fatalf("failed replan: %s %v, failure %q (%v); want it deferred with the failure", b.Status, b.Labels, s.ReplanFailed, err)
	}
	if _, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(b), nil, ""); err != nil {
		t.Fatalf("retry: %v", err)
	}
	b = h.show(id)
	if s, _, err := pipeline.LoadState(b); err != nil || !b.Has(beads.Replan) || s.ReplanFailed != "" || s.Answer != kept.Answer {
		t.Errorf("retried: %s %v, failure %q, answer %q (%v); want it with the planner, with the kept answer", b.Status, b.Labels, s.ReplanFailed, s.Answer, err)
	}
}

// A replan runs on a model of plan's list not at a usage limit, logs its
// start on that model, and a limit it hits pauses that model.
func TestE2EReplanModels(t *testing.T) {
	h := newHarness(t, 2, false)
	clock := newFakeClock(time.Now())
	h.d.SetNow(clock.Now)
	cfg := defaultRepo()
	cfg.Models.Plan = config.ModelList{"codex:gpt-5.5-codex", "claude:claude-opus-5-5"}
	h.r.SetConfig(cfg)
	if _, err := h.d.Control.Update(func(c *config.Control) {
		c.Limits = map[string]config.Limit{"codex": {Until: clock.Now().Add(24 * time.Hour)}}
	}); err != nil {
		t.Fatal(err)
	}
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{asking("x", "Export run history")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Export run history"]
	d, err := BoardRepo(h.r).Bead(h.ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReplan(h.ctx, h.r, id, d.Hash, []pipeline.LeadAnswer{{Choice: "B"}}, ""); err != nil {
		t.Fatal(err)
	}
	var models []string
	h.be.script = func(s agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			models = append(models, s.Model)
			return agentrun.Result{Err: &agentrun.LimitError{Reset: clock.Now().Add(24 * time.Hour)}}
		}
	}
	h.tick()
	h.waitRefine()
	if !slices.Equal(models, []string{"claude-opus-5-5"}) {
		t.Fatalf("replan ran on %q, want claude-opus-5-5", models)
	}
	evs, _ := events.Read(events.Path(h.repo))
	for _, e := range evs {
		if e.Event == events.ReplanStarted && e.Model != "claude:claude-opus-5-5" {
			t.Errorf("replan.started on %q, want claude:claude-opus-5-5", e.Model)
		}
	}
	c, err := h.d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if pipeline.PausedBy(pipeline.InForce(c.Limits, clock.Now()), "claude:claude-opus-5-5") == "" {
		t.Errorf("limits %+v: the replan's limit did not pause its model", c.Limits)
	}
	h.tick()
	h.waitRefine()
	if len(models) != 1 {
		t.Errorf("%d replans with every model of plan's list paused", len(models))
	}
}

// A replan that fails after the lead took the bead back leaves it in Later:
// the failure is not recorded on a bead that is no longer the planner's.
func TestE2EReplanFailingAfterTakeBackStaysInLater(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Taken back mid-run", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(h.show(id)), nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := CancelReplan(h.ctx, h.r, id); err != nil {
		t.Fatal(err)
	}
	if err := h.d.replanFailed(h.ctx, h.r, id, "run-replan-1", h.r.Config().Models.Plan.First(), "the planner crashed"); err != nil {
		t.Fatal(err)
	}
	b := h.show(id)
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != beads.StatusDeferred || !b.Has(beads.SetAside) || s.ReplanFailed != "" {
		t.Errorf("after the run failed: %s %v, failure %q; want it as take-back left it", b.Status, b.Labels, s.ReplanFailed)
	}
	if col := pipeline.Column(b, s, false, time.Now()); col != pipeline.ColLater {
		t.Errorf("column = %q, want %q", col, pipeline.ColLater)
	}
}

// Request replan on a Backlog bead that waits for the lead's answer sends it
// straight to the planner: open, with the hold taken off.
func TestE2ERequestReplanOnHeldBacklogBead(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Held in the Backlog", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	b := h.show(id)
	if err := pipeline.Replannable(b); err != nil {
		t.Fatalf("held in the Backlog: %v; want Request replan offered", err)
	}
	msg, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(b), nil, "")
	if err != nil || !strings.Contains(msg, "went to the planner") {
		t.Fatalf("Request replan: %q, %v; want it sent", msg, err)
	}
	if b := h.show(id); b.Status != beads.StatusOpen || !b.Has(beads.Replan) || b.Has(beads.NeedsHuman) {
		t.Errorf("sent: %s %v; want open with the planner, without the hold", b.Status, b.Labels)
	}
}

// A replan asked for on a held Backlog bead before the table kept it blocked
// with its hold: taking it back parks it, with the hold taken off.
func TestE2ECancelReplanOfHeldBacklogBead(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Held, then sent", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman, beads.Replan}}); err != nil {
		t.Fatal(err)
	}
	if _, err := CancelReplan(h.ctx, h.r, id); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Status != beads.StatusDeferred || !b.Has(beads.SetAside) || b.Has(beads.Replan) || b.Has(beads.NeedsHuman) {
		t.Errorf("taken back: %s %v; want deferred and set aside, off the planner, without the hold", b.Status, b.Labels)
	}
}

// A change that only takes ready off keeps refinement's check: Not now and
// Request replan still take the bead.
func TestE2ERefinedWithoutReadyLaterAndReplan(t *testing.T) {
	for _, tc := range []struct {
		name string
		move func(h *harness, id, seen string) (string, error)
		ok   func(b *beads.Bead) bool
	}{
		{"not now", func(h *harness, id, seen string) (string, error) { return Later(h.ctx, h.r, id, seen) },
			func(b *beads.Bead) bool { return b.Status == beads.StatusDeferred && b.Has(beads.SetAside) }},
		{"request replan", func(h *harness, id, seen string) (string, error) {
			return RequestReplan(h.ctx, h.r, id, seen, nil, "")
		}, func(b *beads.Bead) bool { return b.Has(beads.Replan) && !b.Has(pipeline.Refined) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 0, false)
			id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "No longer ready", Type: "task", Description: "why", Priority: 2})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.Refined}}); err != nil {
				t.Fatal(err)
			}
			if _, err := tc.move(h, id, pipeline.Hash(h.show(id))); err != nil {
				t.Fatal(err)
			}
			if b := h.show(id); !tc.ok(b) {
				t.Errorf("after the move: %s %v", b.Status, b.Labels)
			}
		})
	}
}

// changedAfterShow is a bead store whose bead changes right after it is
// shown, as another writer's would between a read and the write it guards.
type changedAfterShow struct {
	beadStore
	change func()
}

func (c *changedAfterShow) Show(ctx context.Context, id string) (*beads.Bead, error) {
	b, err := c.beadStore.Show(ctx, id)
	if change := c.change; change != nil {
		c.change = nil
		change()
	}
	return b, err
}

// A failed replan is recorded only on the bead as it was read: a status or
// assignee that changed since leaves the bead as the other writer left it,
// with no failure and no record.
func TestE2EReplanFailedIsGuarded(t *testing.T) {
	h := newHarness(t, 0, false)
	for _, c := range []struct {
		name   string
		change beads.Update
	}{
		{"status", beads.Update{Status: beads.StatusDeferred}},
		{"assignee", beads.Update{Assignee: beads.Ptr("eric")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Changed mid-write: " + c.name, Type: "task", Description: "why", Priority: 2})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(h.show(id)), nil, ""); err != nil {
				t.Fatal(err)
			}
			records := len(h.records(id))
			h.setBD(&changedAfterShow{beadStore: h.bd, change: func() {
				if err := h.bd.Update(h.ctx, id, "eric", c.change); err != nil {
					t.Error(err)
				}
			}})
			defer h.setBD(h.bd)
			if err := h.d.replanFailed(h.ctx, h.r, id, "run-replan-1", h.r.Config().Models.Plan.First(), "the planner crashed"); !errors.Is(err, beads.ErrGuard) {
				t.Fatalf("replanFailed = %v, want the guard to refuse", err)
			}
			b := h.show(id)
			s, _, err := pipeline.LoadState(b)
			if err != nil {
				t.Fatal(err)
			}
			if want := c.change.Status; want != "" && b.Status != want {
				t.Errorf("status %s, want the other writer's %s", b.Status, want)
			}
			if want := c.change.Assignee; want != nil && b.Assignee != *want {
				t.Errorf("assignee %q, want the other writer's %q", b.Assignee, *want)
			}
			if !b.Has(beads.Replan) || s.ReplanFailed != "" || len(h.records(id)) != records {
				t.Errorf("after the refused write: labels %v, failure %q, %d records (were %d); want nothing written", b.Labels, s.ReplanFailed, len(h.records(id)), records)
			}
		})
	}
}

// replanListFails is a bead store that cannot list the beads waiting for a
// replan while err is set.
type replanListFails struct {
	beadStore
	err error
}

func (f *replanListFails) List(ctx context.Context, status, label string) ([]beads.Bead, error) {
	if f.err != nil && label == beads.Replan {
		return nil, f.err
	}
	return f.beadStore.List(ctx, status, label)
}

// A failed read of the beads waiting for a replan is logged and starts
// nothing; the replan starts once the read succeeds.
func TestE2EReplanListFails(t *testing.T) {
	h := newHarness(t, 1, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Waiting for the planner", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReplan(h.ctx, h.r, id, pipeline.Hash(h.show(id)), nil, ""); err != nil {
		t.Fatal(err)
	}
	h.be.script = func(agent.Spec) script {
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result { return agentrun.Result{} }
	}
	ctrl, err := h.d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	store := &replanListFails{beadStore: h.bd, err: errors.New("the bead database is locked")}
	h.setBD(store)

	h.d.maybeReplan(h.ctx, h.r, ctrl)
	h.waitRefine()
	if want := h.r.Name + ": replan: bd list: " + store.err.Error() + "\n"; !strings.Contains(h.out.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, h.out.String())
	}
	if got := h.refineEvents(events.ReplanStarted); len(got) != 0 {
		t.Fatalf("replan starts after the failed list: %+v, want none", got)
	}

	store.err = nil
	h.d.maybeReplan(h.ctx, h.r, ctrl)
	h.waitRefine()
	if got := h.refineEvents(events.ReplanStarted); len(got) != 1 || got[0].Bead != id {
		t.Errorf("replan starts after the list succeeded: %+v, want one on %s", got, id)
	}
}

// replanConfirmStore wraps memBeadStore to fail the post-plan Show once the
// plan's Update removes beads.Replan, or to reject that guarded Update so the
// replan mark stays on.
type replanConfirmStore struct {
	*memBeadStore
	showErr        error
	guardPlanWrite bool
	planUpdated    bool
}

func (s *replanConfirmStore) Update(ctx context.Context, id, actor string, u beads.Update) error {
	if slices.Contains(u.Remove, beads.Replan) {
		if s.guardPlanWrite {
			s.guardPlanWrite = false
			return beads.ErrGuard
		}
		if err := s.memBeadStore.Update(ctx, id, actor, u); err != nil {
			return err
		}
		s.planUpdated = true
		return nil
	}
	return s.memBeadStore.Update(ctx, id, actor, u)
}

func (s *replanConfirmStore) Show(ctx context.Context, id string) (*beads.Bead, error) {
	if s.planUpdated && s.showErr != nil {
		return nil, s.showErr
	}
	return s.memBeadStore.Show(ctx, id)
}

func TestReplanConfirmReadBack(t *testing.T) {
	t.Parallel()
	const (
		id     = "demo-1"
		runID  = "factory-replan-confirm"
		prefix = "12:00:00 demo " + id + ": run " + runID + ": "
	)
	change := readyBead("x", "Export run history")
	change.ID, change.Description = id, "You get: run history as JSON."
	raw, err := json.Marshal(contract.Plan{Beads: []contract.PlannedBead{change}})
	if err != nil {
		t.Fatal(err)
	}
	readErr := errors.New("bead store unavailable")

	for _, tt := range []struct {
		name           string
		showErr        error
		guardPlanWrite bool
		wantLog        string
		wantEnded      string
		wantFailed     bool
		wantReady      bool
	}{
		{
			name:      "read fails after plan applied",
			showErr:   readErr,
			wantLog:   prefix + "confirm replan: " + readErr.Error() + "\n",
			wantEnded: "replanned",
			wantReady: true,
		},
		{
			name:      "read succeeds and mark is gone",
			wantLog:   "",
			wantEnded: "replanned",
			wantReady: true,
		},
		{
			name:           "read succeeds and mark stayed on",
			guardPlanWrite: true,
			wantLog:        prefix + id + ": the bead changed, so the plan change was skipped\n",
			wantEnded:      "failed: its plan was filed, but the bead changed meanwhile:",
			wantFailed:     true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mem := newMemBeadStore(beads.Bead{
				ID:          id,
				Title:       "Export run history",
				Type:        "task",
				Status:      beads.StatusOpen,
				Labels:      []string{beads.Replan},
				Description: "Export run history.",
			})
			store := &replanConfirmStore{
				memBeadStore:   mem,
				showErr:        tt.showErr,
				guardPlanWrite: tt.guardPlanWrite,
			}
			r := NewRepo(filepath.Join(t.TempDir(), "demo"), &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:sonnet"}}})
			r.BD = store
			var calls int
			be := planningStartFunc{start: func(context.Context, agent.Spec) (agent.Run, error) {
				calls++
				return completionRun{result: agentrun.Result{Structured: raw, SessionID: "sess-1"}}, nil
			}}
			var out strings.Builder
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, &out)
			d.SetNow(func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) })
			d.Workspace = newFakeWorkspace(t.TempDir())

			d.replan(t.Context(), r, runID, "ws-confirm", id, "claude:sonnet")

			if calls != 1 {
				t.Errorf("planner calls = %d, want 1", calls)
			}
			if got := out.String(); got != tt.wantLog {
				t.Errorf("log = %q, want %q", got, tt.wantLog)
			}
			evs, err := events.Read(events.Path(r.Path))
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(evs, func(e events.Event) bool { return e.Event == events.ReplanEnded })
			if i < 0 {
				t.Fatalf("events %+v lack %s", evs, events.ReplanEnded)
			}
			if tt.wantFailed {
				if !strings.HasPrefix(evs[i].Detail, tt.wantEnded) {
					t.Errorf("%s detail = %q, want prefix %q", events.ReplanEnded, evs[i].Detail, tt.wantEnded)
				}
			} else if evs[i].Detail != tt.wantEnded {
				t.Errorf("%s detail = %q, want %q", events.ReplanEnded, evs[i].Detail, tt.wantEnded)
			}
			b, err := mem.Show(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			s, _, err := pipeline.LoadState(b)
			if err != nil {
				t.Fatal(err)
			}
			if (s.ReplanFailed != "") != tt.wantFailed {
				t.Errorf("ReplanFailed = %q, wantFailed = %v", s.ReplanFailed, tt.wantFailed)
			}
			if b.Has(beads.Ready) != tt.wantReady || b.Has(beads.Replan) {
				t.Errorf("bead labels = %v, want ready=%v and no replan label", b.Labels, tt.wantReady)
			}
		})
	}
}

func TestReplanRecordsOutcome(t *testing.T) {
	t.Parallel()
	const id = "demo-1"
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	limit := fmt.Errorf("turn: %w", &agentrun.LimitError{Reset: now.Add(time.Hour)})
	long := strings.Repeat("no sandbox ", 40) + "left"
	for _, tt := range []struct {
		name       string
		shutdown   bool
		result     agentrun.Result
		startErr   error
		wantDetail string
		wantStop   events.StopCause
		wantPaused bool
		wantFailed string // on the bead; "" leaves it marked for replan
	}{
		{name: "usage limit", result: agentrun.Result{Err: limit}, wantDetail: "usage limit", wantStop: events.StopUsageLimit, wantPaused: true},
		{name: "usage limit during a shutdown", shutdown: true, result: agentrun.Result{Err: limit}, wantDetail: "usage limit", wantStop: events.StopUsageLimit, wantPaused: true},
		{name: "shutdown", shutdown: true, result: agentrun.Result{Killed: true}, wantDetail: "interrupted", wantStop: events.StopInterrupted},
		{name: "failure", startErr: errors.New(long), wantDetail: "failed: " + pipeline.OneLine("the planner could not start: "+long, 200),
			wantFailed: "the planner could not start: " + long},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := NewRepo(filepath.Join(t.TempDir(), "demo"), &config.Repo{Models: config.Models{Plan: config.ModelList{"claude:sonnet"}}})
			store := newMemBeadStore(beads.Bead{ID: id, Title: "Export run history", Type: "task", Status: beads.StatusOpen, Labels: []string{beads.Replan}})
			r.BD = store
			be := planningStartFunc{start: func(context.Context, agent.Spec) (agent.Run, error) {
				if tt.startErr != nil {
					return nil, tt.startErr
				}
				if tt.shutdown {
					cancel()
				}
				return completionRun{result: tt.result}, nil
			}}
			d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, map[string]agent.Backend{"claude": be}, nil, io.Discard)
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "control.json"))
			d.SetNow(func() time.Time { return now })
			d.Workspace = newFakeWorkspace(t.TempDir())

			d.replan(ctx, r, "factory-replan-outcome", "ws-outcome", id, "claude:sonnet")

			evs, err := events.Read(events.Path(r.Path))
			if err != nil {
				t.Fatal(err)
			}
			evs = slices.DeleteFunc(evs, func(e events.Event) bool { return e.Event != events.ReplanEnded })
			if len(evs) != 1 || evs[0].Detail != tt.wantDetail || evs[0].Stop != tt.wantStop {
				t.Errorf("%s = %+v, want one with detail %q and stop %q", events.ReplanEnded, evs, tt.wantDetail, tt.wantStop)
			}
			ctrl, err := d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if _, paused := ctrl.Limits["claude"]; paused != tt.wantPaused {
				t.Errorf("limits = %+v, want claude paused = %t", ctrl.Limits, tt.wantPaused)
			}
			b, err := store.Show(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			s, _, err := pipeline.LoadState(b)
			if err != nil {
				t.Fatal(err)
			}
			if s.ReplanFailed != tt.wantFailed || b.Has(beads.Replan) != (tt.wantFailed == "") {
				t.Errorf("bead labels %v, failure %q; want failure %q, marked for replan only without one", b.Labels, s.ReplanFailed, tt.wantFailed)
			}
		})
	}
}
