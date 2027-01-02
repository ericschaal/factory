package dispatch

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	"github.com/ericschaal/factory/internal/runrec"
)

// waitRefine waits for the refinement round going in the background to end.
// A round that never ends is caught by the test timeout.
func (h *harness) waitRefine() {
	for _, pr := range h.d.planningRuns() {
		<-pr.done
	}
}

func (h *harness) refineEvents(name string) []events.Event {
	evs, _ := events.Read(events.Path(h.repo))
	return slices.DeleteFunc(evs, func(e events.Event) bool { return e.Event != name })
}

// A refinement round runs when the backlog changed and a slot is free. A
// rejected result is repaired; a valid one is applied move by move, skipping
// a bead the lead edited meanwhile, and reported in one message. The round's
// own writes do not start another one; `factory refine` does.
func TestE2ERefine(t *testing.T) {
	h := newHarness(t, 2, false)
	h.be.refine = nil
	mk := func(title, typ, desc string, followUp bool) string {
		h.t.Helper()
		var deps []string
		if followUp {
			deps = []string{"discovered-from:" + h.source()}
		}
		id, err := h.bd.Create(h.ctx, "eric", title, typ, "3", desc, deps)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	cache := mk("Cache the lookup", "task", "it is slow", true)
	if err := h.bd.Update(h.ctx, cache, "eric", beads.Update{Status: "deferred"}); err != nil {
		t.Fatal(err)
	}
	stale := mk("Old crash", "bug", "## Steps to Reproduce\nrun it", true)
	mine := mk("Lead's idea", "task", "later maybe", false)
	edited := mk("Lead's other idea", "task", "rough", false)
	next := mk("Lead's next idea", "task", "worth doing", false)

	// main moves on origin after the lead's checkout was last updated.
	other := filepath.Join(t.TempDir(), "other")
	run(t, h.repo, "git", "clone", "-q", h.gh.remote, other)
	writeFile(t, filepath.Join(other, "new.go"), "package x\n")
	run(t, other, "git", "add", "new.go")
	run(t, other, "git", "commit", "-qm", "new code")
	run(t, other, "git", "push", "-q", "origin", "main")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", h.repo}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out)
	}
	lead := func() string { return git("symbolic-ref", "HEAD") + git("rev-parse", "HEAD") + git("write-tree") }
	leadBefore := lead()

	turns := 0
	var briefs, dirs []string
	var planBrief string
	h.be.script = func(s agent.Spec) script {
		if s.JSONSchema == PlanSchema { // the bead refinement sent the planner
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
				raw, _ := os.ReadFile(strings.TrimPrefix(s.Prompt, "replan "))
				planBrief = string(raw)
				ready := readyBead("n", "Lead's next idea")
				ready.ID = next
				return result(contract.Plan{Beads: []contract.PlannedBead{ready}})
			}
		}
		if s.JSONSchema != RefineSchema {
			return h.implement // the bead refinement made ready
		}
		return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
			if !s.Resume {
				if s.Skill != "refine-backlog" {
					t.Errorf("skill %q", s.Skill)
				}
				b, _ := os.ReadFile(s.Prompt)
				briefs = append(briefs, string(b))
				dirs = append(dirs, s.Dir)
				if _, err := os.Stat(filepath.Join(s.Dir, "new.go")); err != nil {
					t.Errorf("the round's folder %s lacks origin's latest commit: %v", s.Dir, err)
				}
			}
			turns++
			spec := &contract.Respec{Title: "Cache the lookup", Description: "it is slow", Criteria: []string{"a test shows one call"},
				Design: "lookup.go. Out of scope: eviction.", WritePaths: []string{"lookup.go", "lookup_test.go"}, Size: "s", Rating: contract.Rating{Urgent: "yes"}}
			switch turns {
			case 1: // rejected: a bead outside the backlog
				return refineResult(contract.Refine{Moves: []contract.Move{{ID: "t-nope", Action: "defer", Reason: "x"}}})
			case 2:
				// The lead edits a bead while the round runs.
				run(t, h.repo, "bd", "update", edited, "--title", "Lead's sharper idea")
				return refineResult(contract.Refine{
					Moves: []contract.Move{
						{ID: cache, Action: "ready", Reason: "small and useful", Spec: spec},
						{ID: stale, Action: "close", Reason: "fixed by the rewrite"},
						{ID: mine, Action: "defer", Reason: "not now"},
						{ID: edited, Action: "plan", Reason: "worth doing next"},
						{ID: next, Action: "plan", Reason: "worth doing next"},
					},
					Ideas: []contract.Idea{{Title: "Drop the dead helper", Type: "chore", Description: "prune: nothing calls it", Rating: contract.Rating{Urgent: "no"}}},
					Notes: "Consider closing " + mine + ".",
				})
			}
			return refineResult(contract.Refine{})
		}
	}

	writeFile(t, charterPath(h.repo), "1. Prune dead code.\n") // becomes the brief's purpose
	h.tick()
	h.waitRefine()
	state, _, err := pipeline.LoadState(h.show(cache))
	if err != nil || !slices.Equal(state.WritePaths, []string{"lookup.go", "lookup_test.go"}) {
		t.Fatalf("refined paths %v, error %v", state.WritePaths, err)
	}

	if turns != 2 {
		t.Errorf("%d turns, want 2 (one repair)", turns)
	}
	if len(dirs) != 1 || dirs[0] == h.repo {
		t.Errorf("the round ran in %v, not a worktree of origin", dirs)
	}
	if _, err := os.Stat(filepath.Join(h.repo, "new.go")); err == nil {
		t.Error("the round updated the lead's working tree")
	}
	if got := lead(); got != leadBefore {
		t.Errorf("the lead's checkout changed:\n%s\nwas\n%s", got, leadBefore)
	}
	if _, err := os.Stat(h.ws.dir(planningWS(h.r))); err == nil {
		t.Error("the round's worktree is left after it")
	}
	if c := h.show(cache); c.Status != "open" || !c.Has(beads.Ready) || !c.Has(pipeline.Refined) || c.Stage() != "" || !c.Has(pipeline.UrgentYes) {
		t.Errorf("made ready: %+v", c)
	}
	if s := h.show(stale).Status; s != "closed" {
		t.Errorf("follow-up %s", s)
	}
	if s := h.show(mine).Status; s != "deferred" {
		t.Errorf("lead's bead %s", s)
	}
	if e := h.show(edited); e.Title != "Lead's sharper idea" || e.Has(beads.Replan) {
		t.Errorf("a move on a bead the lead edited was applied: %q, labels %v", e.Title, e.Labels)
	}
	if n := h.show(next); !n.Has(beads.Replan) || !n.Has(pipeline.RefineSent) || n.Status != "open" {
		t.Errorf("sent to the planner: status %s, labels %v", n.Status, n.Labels)
	}
	ideas, _ := h.bd.ListFull(h.ctx, "deferred", "")
	if !slices.ContainsFunc(ideas, func(b beads.Bead) bool {
		return b.Title == "Drop the dead helper" && b.CreatedBy == pipeline.ActorRefine && b.Has(beadtype.SourceLabel(beadtype.Refine))
	}) {
		t.Errorf("idea not filed deferred by refinement: %+v", ideas)
	}
	if n := len(h.refineEvents(events.RefineMove)); n != 5 {
		t.Errorf("%d moves logged, want 5", n)
	}
	msg := h.n.texts()
	want := "<b>🧹 Backlog</b> t\n1 made ready, 1 sent to the planner, 1 deferred, 1 closed, 1 new ideas.\nReady: Cache the lookup (" + cache + ")"
	if msg != want {
		t.Errorf("message\n%s\nwant\n%s", msg, want)
	}
	if n := len(h.refineEvents(events.RefineNotes)); n != 1 {
		t.Errorf("%d notes logged, want 1", n)
	}

	// Its own writes do not start another round, nor does the priority the
	// next tick computes from the rating; the planner takes the bead it sent,
	// and makes it ready for the lead.
	h.tick()
	h.waitRefine()
	if c := h.show(cache); c.Priority != 1 {
		t.Errorf("rated urgent: P%d, want P1", c.Priority)
	}
	if !strings.HasPrefix(planBrief, "# Plan "+next) {
		t.Errorf("the planner's brief:\n%s", planBrief)
	}
	if n := h.show(next); !n.Has(beads.Ready) || n.Has(beads.Replan) {
		t.Errorf("planned: labels %v", n.Labels)
	}
	if n := len(h.refineEvents(events.RefineStarted)); n != 1 {
		t.Fatalf("%d rounds after its own writes, want 1", n)
	}

	// The lead asks for one: it starts, and the request is cleared.
	if _, err := RequestRefine(h.d.Control, h.r); err != nil {
		t.Fatal(err)
	}
	h.until("a forced round", 5, func() bool { return len(h.refineEvents(events.RefineStarted)) == 2 })
	h.waitRefine()
	if c, _ := h.d.Control.Load(); len(c.Refine) != 0 {
		t.Errorf("request not cleared: %v", c.Refine)
	}
	// The queue was empty: the first round may fill both slots. The
	// planner's ready bead comes back to refinement to be shaped.
	if !strings.Contains(briefs[0], "up to 2 bead(s) ready without the lead's approval") {
		t.Errorf("the first brief does not offer both slots:\n%s", briefs[0])
	}
	if len(briefs) != 2 || !strings.Contains(briefs[1], next) {
		t.Errorf("the second brief does not offer the planner's ready bead %s:\n%s", next, briefs[len(briefs)-1])
	}
	if n := len(h.refineEvents(events.RefineEnded)); n != 2 {
		t.Errorf("%d rounds ended, want 2", n)
	}

	// The refined bead finishing is a change: the next round may make more
	// ready, with nothing else in the backlog changed. (A start already
	// frees room; finishing makes sure of it.)
	h.until("no runs", 20, func() bool { return len(h.d.liveRuns()) == 0 })
	run(t, h.repo, "bd", "update", cache, "--status", "closed", "--assignee", "")
	h.until("a round after the refined bead finished", 5, func() bool { return len(h.refineEvents(events.RefineStarted)) == 3 })
	h.waitRefine()
	if !strings.Contains(briefs[len(briefs)-1], "up to 2 bead(s) ready without the lead's approval") {
		t.Errorf("the round after it does not offer both slots again:\n%s", briefs[len(briefs)-1])
	}
}

func TestE2ERefineForcedByCheckout(t *testing.T) {
	h := newHarness(t, 2, false)
	h.tick()
	h.waitRefine()
	if n := len(h.refineEvents(events.RefineStarted)); n != 1 {
		t.Fatalf("initial rounds = %d, want 1", n)
	}

	other := testRepo(&Repo{
		Name: h.r.Name,
		Path: filepath.Join(t.TempDir(), h.r.Name),
		BD:   h.r.BD,
	}, h.r.Config())
	other.Log = events.Open(other.Path, other.Name)
	load := func() *config.Control {
		t.Helper()
		c, err := h.d.Control.Load()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	if _, err := RequestRefine(h.d.Control, other); err != nil {
		t.Fatal(err)
	}
	ctrl := load()
	if due := h.d.refineDue(h.ctx, h.r, ctrl, true); due != nil {
		t.Errorf("request for %s made a round due in %s (forced=%t)", other.Path, h.r.Path, due.forced)
	}
	if due := h.d.refineDue(h.ctx, other, ctrl, true); due == nil || !due.forced {
		t.Errorf("request did not force a round in %s", other.Path)
	}

	if _, err := RequestRefine(h.d.Control, h.r); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.waitRefine()
	if n := len(h.refineEvents(events.RefineStarted)); n != 2 {
		t.Errorf("rounds after own request = %d, want 2", n)
	}
	if got := load().Refine; !slices.Equal(got, []string{other.Path}) {
		t.Errorf("pending requests = %v, want [%s]", got, other.Path)
	}
}

// While the event log cannot be read, the dispatcher does not know the last
// round: it starts none, not even a requested one, and builds go on. Once
// the log reads again the recorded round counts, here a failed one that
// holds the next automatic round back.
func TestE2ERefineWaitsForAReadableJournal(t *testing.T) {
	h := newHarness(t, 2, false)
	const failed = "factory-refine-failed"
	at := time.Now().Add(-time.Minute)
	for _, e := range []events.Event{
		{Event: events.RefineStarted, Run: failed, Time: at},
		{Event: events.RefineEnded, Run: failed, Detail: pipeline.NotApplied, Time: at},
	} {
		if err := h.r.Log.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	restore := blockJournal(t, h.r)
	request := func(keys ...string) {
		t.Helper()
		if _, err := h.d.Control.Update(func(c *config.Control) { c.Refine = keys }); err != nil {
			t.Fatal(err)
		}
	}
	request(controlKey(h.r))
	if _, err := RequestRefine(h.d.Control, h.r); err == nil {
		t.Error("RequestRefine succeeded with an unreadable journal")
	}
	ctrl, err := h.d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if due := h.d.refineDue(h.ctx, h.r, ctrl, true); due != nil {
		t.Errorf("a round is due with an unreadable journal (forced=%t)", due.forced)
	}

	id := h.bead("Build", "a.txt", "a\n")
	h.until("the build", 20, func() bool {
		if n := len(h.d.planningRuns()); n != 0 {
			t.Fatalf("%d planning runs with an unreadable journal, want 0", n)
		}
		return len(h.records(id)) > 0
	})
	if !strings.Contains(h.out.String(), "refinement waits: read the event log") {
		t.Errorf("the read failure is not logged:\n%s", h.out.String())
	}

	request()
	restore()
	h.tick()
	h.waitRefine()
	if n := len(h.refineEvents(events.RefineStarted)); n != 1 {
		t.Fatalf("%d rounds in the journal after it reads again, want only the recorded one while it backs off", n)
	}
	if _, err := RequestRefine(h.d.Control, h.r); err != nil {
		t.Fatal(err)
	}
	h.until("the requested round", 5, func() bool { return len(h.refineEvents(events.RefineStarted)) == 2 })
	h.waitRefine()
}

// RequestRefine saves no request it cannot answer for: an unreadable event
// log is an error, a missing one a repo that never ran a round.
func TestRequestRefineReadsTheJournalFirst(t *testing.T) {
	r := NewRepo(t.TempDir(), &config.Repo{})
	ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	if err := os.MkdirAll(events.Path(r.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestRefine(ctrl, r); err == nil {
		t.Error("RequestRefine succeeded with an unreadable journal")
	}
	if c, err := ctrl.Load(); err != nil || len(c.Refine) != 0 {
		t.Errorf("requests saved with an unreadable journal: %v, %v", c.Refine, err)
	}

	if err := os.Remove(events.Path(r.Path)); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestRefine(ctrl, r); err != nil {
		t.Fatalf("RequestRefine with no journal yet: %v", err)
	}
	if c, err := ctrl.Load(); err != nil || !slices.Equal(c.Refine, []string{controlKey(r)}) {
		t.Errorf("requests = %v, %v, want [%s]", c.Refine, err, controlKey(r))
	}
}

// refineResult returns r as an agent would: lists as arrays, never null.
func refineResult(r contract.Refine) agentrun.Result {
	if r.Moves == nil {
		r.Moves = []contract.Move{}
	}
	if r.Ideas == nil {
		r.Ideas = []contract.Idea{}
	}
	for i, m := range r.Moves {
		if m.Spec == nil {
			continue
		}
		s := *m.Spec
		if s.Risks == nil {
			s.Risks = contract.Risks{}
		}
		if s.Covered == nil {
			s.Covered = contract.CoveredRisks{}
		}
		r.Moves[i].Spec = &s
	}
	return result(r)
}

// source is a closed bead a follow-up was discovered from.
func (h *harness) source() string {
	h.t.Helper()
	id, err := h.bd.Create(h.ctx, "eric", "Shipped work", "task", "2", "done", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.bd.Close(h.ctx, id, "eric", "merged"); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// Applying an update move writes risk labels to bd, and removes the ones the
// spec no longer names.
func TestApplyRefineRisks(t *testing.T) {
	h := newHarness(t, 1, false)
	mk := func(title string) string {
		t.Helper()
		id, err := h.bd.Create(h.ctx, "eric", title, "task", "3", "desc", []string{"discovered-from:" + h.source()})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ciBead := mk("Show failing test logs in CI")
	secBead := mk("Rotate signing keys")
	keepBead := mk("Already risky")
	if err := h.bd.Update(h.ctx, keepBead, "eric", beads.Update{Add: []string{beadtype.AllowWorkflows, beadtype.RiskLabel("security")}}); err != nil {
		t.Fatal(err)
	}

	all, err := h.bd.ListFull(h.ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		t.Fatal(err)
	}
	in := contract.RefineInput{Backlog: pipeline.Backlog(all), Ready: 1}
	out := contract.Refine{
		Moves: []contract.Move{
			{ID: ciBead, Action: "update", Reason: "edits .github/", Spec: &contract.Respec{
				Title: "Show failing test logs in CI", Description: "desc", Size: "s", Rating: contract.Rating{Urgent: "no"}, Risks: []string{"ci-workflows"}}},
			{ID: secBead, Action: "update", Reason: "touches security", Spec: &contract.Respec{
				Title: "Rotate signing keys", Description: "desc", Size: "s", Rating: contract.Rating{Urgent: "no"}, Risks: []string{"security"}}},
			{ID: keepBead, Action: "update", Reason: "sharper spec", Spec: &contract.Respec{
				Title: "Already risky, updated", Description: "desc", Size: "s", Rating: contract.Rating{Urgent: "no"}, Risks: []string{"security"}}},
		},
	}
	if err := out.Check(in); err != nil {
		t.Fatalf("Check: %v", err)
	}
	h.d.applyRefine(h.ctx, h.r, h.d.Now, "r-risks", in, out, "claude:sonnet", "s-1")

	if b := h.show(ciBead); !b.Has(beadtype.AllowWorkflows) || b.Stage() != "" {
		t.Errorf("ci bead: labels %v stage %q, want %s and no stage", b.Labels, b.Stage(), beadtype.AllowWorkflows)
	}
	if b := h.show(secBead); !b.Has(beadtype.RiskLabel("security")) || b.Stage() != "" {
		t.Errorf("security bead: labels %v stage %q, want risk:security and no stage", b.Labels, b.Stage())
	}
	// A risk the bead's goal covers is marked so, with the goal's words in
	// the bead's state, and waits for no Approve.
	in.Product = contract.Brief{Goals: []contract.Goal{{ID: "sound-code", Goal: "Restructure code that fights its model.", Done: "d"}}}
	covered := contract.Refine{Moves: []contract.Move{{ID: secBead, Action: "ready", Reason: "the goal asks for it", Spec: &contract.Respec{
		Title: "Rotate signing keys", Description: "desc", Criteria: []string{"c"}, Design: "Out of scope: x", Size: "s",
		Rating: contract.Rating{Urgent: "no", Goal: "sound-code"}, Covered: contract.CoveredRisks{{Risk: "design", Quote: "restructure code"}}}}}}
	all, err = h.bd.ListFull(h.ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		t.Fatal(err)
	}
	in.Backlog = pipeline.Backlog(all)
	if err := covered.Check(in); err != nil {
		t.Fatalf("Check: %v", err)
	}
	h.d.applyRefine(h.ctx, h.r, h.d.Now, "r-covered", in, covered, "claude:sonnet", "s-1")
	b := h.show(secBead)
	s, _, err := pipeline.LoadState(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := pipeline.CoveredRisks(b, s); b.Has(beadtype.RiskLabel("security")) || !pipeline.Queueable(b) || len(got) != 1 || got[0].Goal != "sound-code" || got[0].Quote != "restructure code" {
		t.Errorf("covered bead: labels %v, covered %+v, want design covered by sound-code, security off and nothing to approve", b.Labels, got)
	}
	if b := h.show(keepBead); b.Title != "Already risky, updated" || b.Has(beadtype.AllowWorkflows) || !b.Has(beadtype.RiskLabel("security")) {
		t.Errorf("keep bead: title %q labels %v, want updated title, risk:security kept and %s off", b.Title, b.Labels, beadtype.AllowWorkflows)
	}
}

func addApprovalWaiter(t *testing.T, h *harness) {
	t.Helper()
	risk := beadtype.RiskLabel(beadtype.Risks[0].Name)
	if _, err := h.bd.createFixture(h.ctx, beads.Spec{Title: "Shaped", Type: "task", Priority: 2, Description: "x",
		Labels: []string{beads.Ready, pipeline.Refined, risk}}); err != nil {
		t.Fatal(err)
	}
}

// At cap 1, queued new builds fill the queue, so a due refinement round may
// make nothing ready: it takes no turn from them, and starts on the first
// slot no build wants. (pipeline.TakeTurns covers a round with room taking
// turns, and TestLastRefineNextTurn the turn read back after a restart.)
func TestE2ERefineWithNoRoomTakesNoTurn(t *testing.T) {
	h := newHarness(t, 1, false)
	addApprovalWaiter(t, h)
	if _, err := RequestRefine(h.d.Control, h.r); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c"} {
		h.bead("Build "+n, n+".txt", n+"\n")
	}
	// order is the builds (b) and rounds (r) started so far, oldest first.
	order := func() string {
		evs, _ := events.Read(events.Path(h.repo))
		var s string
		for _, e := range evs {
			switch {
			case e.Event == events.RunStarted && e.Detail == "implement-bead new":
				s += "b"
			case e.Event == events.RefineStarted:
				s += "r"
			}
		}
		return s
	}
	h.until("a round", 30, func() bool {
		h.waitRefine()
		return strings.Contains(order(), "r")
	})
	if got := order(); !strings.HasPrefix(got, "bbbr") {
		t.Errorf("started %q, want every build before the round (bbbr)", got)
	}
	if n := len(h.refineEvents(events.RefineWaited)); n != 0 {
		t.Errorf("%d turns taken by builds, want none", n)
	}
}

// A round with a full queue is told so, and its other moves still apply: it
// closes a follow-up that repeats another bead, rewrites a deferred one and
// files an idea. Those writes, as bd stores them, start no other round.
func TestE2ERefineWithNoRoomClosesADuplicate(t *testing.T) {
	h := newHarness(t, 1, false)
	addApprovalWaiter(t, h)
	if _, err := h.bd.createFixture(h.ctx, beads.Spec{Title: "Adopt a branch", Type: "task", Priority: 2, Description: "x",
		Labels: []string{beads.Ready, pipeline.Refined, beadtype.AdoptLabel("existing-branch")}}); err != nil {
		t.Fatal(err)
	}
	dup, err := h.bd.Create(h.ctx, "eric", "Same crash again", "bug", "3", "## Steps to Reproduce\nrun it", []string{"discovered-from:" + h.source()})
	if err != nil {
		t.Fatal(err)
	}
	later, err := h.bd.Create(h.ctx, "eric", "Cache it", "task", "3", "rough", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bd.Update(h.ctx, later, "eric", beads.Update{Status: "deferred"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, charterPath(h.repo), "1. Prune dead code.\n") // becomes the brief's purpose
	var brief string
	rounds := 0
	h.be.refine = func(_ context.Context, s agent.Spec, _ <-chan struct{}) agentrun.Result {
		rounds++
		raw, _ := os.ReadFile(s.Prompt)
		brief = string(raw)
		spec := &contract.Respec{Title: "Cache the lookup", Description: "it is slow\n\nsee the trace", Criteria: []string{"a test shows one call", "nothing else changes"},
			Design: "lookup.go. Out of scope: eviction.", Size: "m", Rating: contract.Rating{Urgent: "no"}}
		return refineResult(contract.Refine{
			Moves: []contract.Move{
				{ID: dup, Action: "close", Reason: "repeats the shaped bead"},
				{ID: later, Action: "update", Reason: "sharper", Spec: spec},
			},
			Ideas: []contract.Idea{{Title: "Drop the dead helper", Type: "chore", Description: "prune: nothing calls it", Rating: contract.Rating{Urgent: "no"}}},
		})
	}
	h.tick()
	h.waitRefine()
	if !strings.Contains(brief, "up to 0 bead(s) ready without the lead's approval") ||
		!strings.Contains(brief, "up to 0 bead(s) ready that need the lead's approval") {
		t.Errorf("the brief does not show both limits are full:\n%s", brief)
	}
	if s := h.show(dup).Status; s != "closed" {
		t.Errorf("duplicate %s, want closed", s)
	}
	if msg := h.n.texts(); !strings.Contains(msg, "1 closed") {
		t.Errorf("message %q", msg)
	}
	if b := h.show(later); b.Title != "Cache the lookup" || b.Status != "deferred" {
		t.Errorf("updated: %q %s", b.Title, b.Status)
	}
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if rounds != 1 {
		t.Errorf("%d rounds, want 1: the round's own writes started another", rounds)
	}
}

// A round whose move is skipped because the lead changed the bead while it
// ran ends so that the next round sees the change: the lead's Queue it on
// a ready bead refinement is shaping still gets it shaped and queued, with
// no other backlog edit.
func TestE2ERefineRetriesABeadChangedMidRound(t *testing.T) {
	h := newHarness(t, 1, false)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("f", "Fresh")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Fresh"]
	rounds := 0
	h.be.refine = func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		rounds++
		if rounds == 1 {
			// The lead queues it after the brief was written.
			if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
				t.Error(err)
			}
		}
		spec := &contract.Respec{Title: "Fresh", Description: "why it matters", Criteria: []string{"it works"},
			Design: "x.go. Out of scope: the rest.", Size: "s", Rating: contract.Rating{Urgent: "no"}}
		return refineResult(contract.Refine{Moves: []contract.Move{{ID: id, Action: "ready", Reason: "small", Spec: spec}}})
	}
	h.tick()
	h.waitRefine()
	if b := h.show(id); b.Has(pipeline.Refined) || !b.Has(pipeline.QueueRequest) {
		t.Fatalf("after the first round: %v; want its move skipped, the request kept", b.Labels)
	}
	h.until("a later round shaped and queued it", 10, func() bool {
		h.waitRefine()
		return len(h.beadEvents(id, events.BeadQueued)) == 1
	})
	if rounds != 2 {
		t.Errorf("%d rounds, want 2", rounds)
	}
}

func TestE2ERefineRechecksPrerequisites(t *testing.T) {
	h := newHarness(t, 1, false)
	first, next := readyBead("a", "QR only"), readyBead("b", "Settings")
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{first, next}})
	if err != nil {
		t.Fatal(err)
	}
	qr, settings := ids[first.Title], ids[next.Title]
	round := 0
	h.be.refine = func(_ context.Context, s agent.Spec, _ <-chan struct{}) agentrun.Result {
		round++
		switch round {
		case 1:
			run(t, h.repo, "bd", "dep", "add", settings, qr)
		case 3:
			run(t, h.repo, "bd", "reopen", qr)
		case 2, 4:
			brief, err := os.ReadFile(s.Prompt)
			if err != nil || !strings.Contains(string(brief), settings+" — Settings waits on "+qr) {
				t.Errorf("missing dependency in brief: %s (%v)", brief, err)
			}
			return refineResult(contract.Refine{})
		}
		spec := &contract.Respec{
			Title: next.Title, Description: next.Description, Criteria: next.Criteria, Design: next.Design,
			Size: next.Size, Rating: contract.Rating{Urgent: "no"}, Risks: contract.Risks{"security"},
		}
		move := contract.Move{ID: settings, Action: "ready", Reason: "next", Spec: spec}
		return refineResult(contract.Refine{Moves: []contract.Move{move}})
	}
	for _, want := range []int{2, 4} {
		for range 2 {
			h.tick()
			h.waitRefine()
		}
		if round != want || h.show(settings).Has(pipeline.Refined) {
			t.Fatalf("rounds %d, want %d with the stale move skipped and the new dependency seen", round, want)
		}
		run(t, h.repo, "bd", "close", qr)
	}
	h.tick()
	h.waitRefine()
	if b := h.show(settings); round != 5 || !pipeline.Shaped(b) || pipeline.Queueable(b) {
		t.Fatalf("rounds %d, labels %v, want the dependent waiting for its own approval", round, b.Labels)
	}
}

// A round a usage limit stopped says so on its end event, beside the
// fingerprint that makes the next round wait as after any round that applied
// nothing.
func TestE2ERefineUsageLimitRecordsStopCause(t *testing.T) {
	h := newHarness(t, 1, false)
	h.be.refine = func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		return agentrun.Result{Err: &agentrun.LimitError{Line: "Claude usage limit reached", Reset: time.Now().Add(time.Hour)}}
	}
	h.tick()
	h.waitRefine()
	ended := h.refineEvents(events.RefineEnded)
	if len(ended) != 1 || ended[0].Stop != events.StopUsageLimit || ended[0].Detail != pipeline.NotApplied {
		t.Fatalf("refine.ended = %+v, want one with stop %q and detail %q", ended, events.StopUsageLimit, pipeline.NotApplied)
	}
	last, err := h.d.lastRefine(h.r)
	if err != nil {
		t.Fatal(err)
	}
	if last.Fingerprint != pipeline.NotApplied || last.Fails != 1 {
		t.Errorf("last round = %+v, want fingerprint %q and one failure", last, pipeline.NotApplied)
	}
}

func TestE2ERefineChangesRating(t *testing.T) {
	h := newHarness(t, 1, false)
	h.setBD(h.bd.Client)
	id, err := h.r.BD.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned,
		Title: "Rate me", Type: "task", Labels: []string{pipeline.UrgentNo},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.be.refine = func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		return refineResult(contract.Refine{Moves: []contract.Move{{
			ID: id, Action: "rate", Reason: "now urgent", Rating: &contract.Rating{Urgent: "yes"},
		}}})
	}
	h.tick()
	h.waitRefine()
	if b := h.show(id); !b.Has(pipeline.UrgentYes) || b.Has(pipeline.UrgentNo) || b.Status != beads.StatusOpen {
		t.Fatalf("want an open bead rerated to urgent: %+v\n%s", b, h.out.String())
	}
}

// The lead's Queue it on a ready bead during a round whose result leaves
// that bead out: the round did not see the request, so the next round
// shapes it with no other backlog edit.
func TestE2ERefineSeesARequestMadeMidRound(t *testing.T) {
	h := newHarness(t, 1, false)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("f", "Fresh")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Fresh"]
	rounds := 0
	h.be.refine = func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		rounds++
		if rounds == 1 {
			if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
				t.Error(err)
			}
			return refineResult(contract.Refine{})
		}
		spec := &contract.Respec{Title: "Fresh", Description: "why it matters", Criteria: []string{"it works"},
			Design: "x.go. Out of scope: the rest.", Size: "s", Rating: contract.Rating{Urgent: "no"}}
		return refineResult(contract.Refine{Moves: []contract.Move{{ID: id, Action: "ready", Reason: "small", Spec: spec}}})
	}
	h.tick()
	h.waitRefine()
	if b := h.show(id); b.Has(pipeline.Refined) || !b.Has(pipeline.QueueRequest) {
		t.Fatalf("after the first round: %v; want it unshaped, with the request", b.Labels)
	}
	h.until("a later round shaped and queued it", 10, func() bool {
		h.waitRefine()
		return len(h.beadEvents(id, events.BeadQueued)) == 1
	})
	if rounds != 2 {
		t.Errorf("%d rounds, want 2", rounds)
	}
}

// The lead's Queue it on a ready bead during a round that only rates it,
// leaving its rating as it was: the round counts the bead as written but
// never saw the request, so the next round shapes it with no other backlog
// edit.
func TestE2ERefineSeesARequestOnABeadItRated(t *testing.T) {
	h := newHarness(t, 1, false)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("f", "Fresh")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Fresh"]
	// Rated already: the round's rate move leaves it as it is.
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{pipeline.UrgentNo}}); err != nil {
		t.Fatal(err)
	}
	rounds := 0
	h.be.refine = func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		rounds++
		if rounds == 1 {
			if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
				t.Error(err)
			}
			return refineResult(contract.Refine{Moves: []contract.Move{{ID: id, Action: "rate", Reason: "as it was", Rating: &contract.Rating{Urgent: "no"}}}})
		}
		spec := &contract.Respec{Title: "Fresh", Description: "why it matters", Criteria: []string{"it works"},
			Design: "x.go. Out of scope: the rest.", Size: "s", Rating: contract.Rating{Urgent: "no"}}
		return refineResult(contract.Refine{Moves: []contract.Move{{ID: id, Action: "ready", Reason: "small", Spec: spec}}})
	}
	h.tick()
	h.waitRefine()
	if b := h.show(id); b.Has(pipeline.Refined) || !b.Has(pipeline.QueueRequest) {
		t.Fatalf("after the first round: %v; want it unshaped, with the request", b.Labels)
	}
	h.until("a later round shaped and queued it", 10, func() bool {
		h.waitRefine()
		return len(h.beadEvents(id, events.BeadQueued)) == 1
	})
	if rounds != 2 {
		t.Errorf("%d rounds, want 2", rounds)
	}
}

// A change that sends a shaped bead back to Shaping while a round runs, which
// was not given that bead, outdates the round: the next round is given the
// bead with no other backlog edit (factory-958r).
func TestE2ERefineSeesABeadChangedMidRound(t *testing.T) {
	h := newHarness(t, 2, false) // room beside the shaped bead
	a := readyBead("a", "Shaped")
	a.Risks = []string{"design"} // waits for Approve, so it does not queue
	// Another bead in the backlog, so the first round is due.
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a, readyBead("o", "Other")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids[a.Title]
	h.refine(id)
	a.ID = id
	a.Design = "y.go. Out of scope: the rest."
	var briefs []string
	h.be.refine = func(_ context.Context, s agent.Spec, _ <-chan struct{}) agentrun.Result {
		b, _ := os.ReadFile(s.Prompt)
		briefs = append(briefs, string(b))
		if len(briefs) == 1 {
			if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}}); err != nil {
				t.Error(err)
			}
		}
		return refineResult(contract.Refine{})
	}
	h.tick()
	h.waitRefine()
	if len(briefs) != 1 || strings.Contains(briefs[0], "y.go") {
		t.Fatalf("first round: %d briefs; want one, without the changed design\n%s", len(briefs), h.out.String())
	}
	h.until("a later round was given the changed bead", 10, func() bool {
		h.waitRefine()
		return len(briefs) >= 2 && strings.Contains(briefs[len(briefs)-1], "y.go")
	})
}

// Applying a round writes each allowed move once, guarded: a deferred bead
// loses its queue request and its event says so, a closed one records
// refinement's reason, and a move the table refuses writes nothing.
func TestApplyRefineThroughTheMoveTable(t *testing.T) {
	h := newHarness(t, 1, false)
	mk := func(title string, u *beads.Update) string {
		t.Helper()
		id, err := h.bd.Create(h.ctx, "eric", title, "task", "3", "desc", []string{"discovered-from:" + h.source()})
		if err != nil {
			t.Fatal(err)
		}
		if u != nil {
			if err := h.bd.Update(h.ctx, id, "eric", *u); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	requested := mk("Asked for by the lead", &beads.Update{Add: []string{pipeline.QueueRequest}})
	plain := mk("Not asked for", nil)
	later := mk("In Later already", &beads.Update{Status: beads.StatusDeferred})
	dup := mk("A duplicate", &beads.Update{Status: beads.StatusDeferred, Add: []string{beads.Ready}})
	sent := mk("Unclear", &beads.Update{Status: beads.StatusDeferred})

	all, err := h.bd.ListFull(h.ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		t.Fatal(err)
	}
	in := contract.RefineInput{Backlog: pipeline.Backlog(all), Plan: 1}
	out := contract.Refine{Moves: []contract.Move{
		{ID: requested, Action: "defer", Reason: "not now"},
		{ID: plain, Action: "defer", Reason: "not now either"},
		{ID: later, Action: "defer", Reason: "again"},
		{ID: dup, Action: "close", Reason: "repeats " + plain},
		{ID: sent, Action: "plan", Reason: "what is it for?"},
	}}
	before := h.show(later)
	_, rw := h.d.applyRefine(h.ctx, h.r, h.d.Now, "r-moves", in, out, "claude:sonnet", "s-1")

	details := map[string]string{}
	for _, e := range h.refineEvents(events.RefineMove) {
		details[e.Bead] = e.Detail
	}
	if b := h.show(requested); b.Status != beads.StatusDeferred || b.Has(pipeline.QueueRequest) {
		t.Errorf("deferred with a request: %s %v, want deferred and the request cleared", b.Status, b.Labels)
	}
	if got, want := details[requested], "defer: not now"+pipeline.RequestCleared; got != want {
		t.Errorf("the deferred request's event says %q, want %q", got, want)
	}
	if b := h.show(plain); b.Status != beads.StatusDeferred || details[plain] != "defer: not now either" {
		t.Errorf("deferred without a request: %s, event %q", b.Status, details[plain])
	}
	// Closed in the one guarded write, so nobody holds it; refinement's
	// reason is in the move's record, its comment and its event.
	why := "repeats " + plain
	closed := h.show(dup)
	h.assertClosed(closed)
	if closed.Assignee != "" || closed.Has(beads.Ready) {
		t.Errorf("closed: assignee %q, labels %v", closed.Assignee, closed.Labels)
	}
	if recs := h.records(dup); len(recs) != 1 || recs[0].Skill != runrec.SkillRefine || recs[0].Mode != "close" || !strings.HasPrefix(recs[0].Handoff, why) {
		t.Errorf("the close's record: %+v, want refinement's close with its reason", recs)
	}
	if notes, err := h.bd.Comments(h.ctx, dup); err != nil || len(notes) != 1 || !strings.Contains(notes[0].Text, why) {
		t.Errorf("the close's comment: %+v, %v", notes, err)
	}
	if details[dup] != "close: "+why {
		t.Errorf("the close's event says %q", details[dup])
	}
	if b := h.show(sent); b.Status != beads.StatusOpen || !b.Has(beads.Replan) || !b.Has(pipeline.RefineSent) {
		t.Errorf("sent to the planner: %s %v", b.Status, b.Labels)
	}
	// One write each: the move's record is in the state the write carried.
	for _, id := range []string{requested, plain, dup, sent} {
		if recs := h.records(id); len(recs) != 1 || recs[0].Run != "r-moves" {
			t.Errorf("%s: records %+v, want the move's one", id, recs)
		}
		h.stateIsRecords(id)
	}
	// Refused: nothing written, and the dispatcher's log says why.
	if b := h.show(later); !b.UpdatedAt.Equal(before.UpdatedAt) || len(h.records(later)) != 0 || details[later] != "" {
		t.Errorf("the refused defer wrote: updated %s (was %s), records %+v, event %q", b.UpdatedAt, before.UpdatedAt, h.records(later), details[later])
	}
	if log := h.out.String(); !strings.Contains(log, later+": refinement defer skipped: cannot refine-defer from later") {
		t.Errorf("the refused defer is not in the log:\n%s", log)
	}
	if len(rw.writes) != 4 || rw.outdated {
		t.Errorf("round writes %+v, want the four allowed moves and nothing outdated", rw)
	}
}

// A close whose guard no longer holds writes nothing: the bead keeps its
// status, its labels with the lead's queue request, its state and whoever
// took it, and has no record of a close.
func TestApplyRefineCloseRefusedWritesNothing(t *testing.T) {
	h := newHarness(t, 1, false)
	for _, c := range []struct {
		name   string
		change beads.Update
	}{
		{"status", beads.Update{Status: beads.StatusDeferred}},
		{"assignee", beads.Update{Assignee: beads.Ptr("eric")}},
		{"metadata", beads.Update{State: pipeline.State{V: pipeline.StateVersion, Answer: "A newer answer"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, err := h.bd.Create(h.ctx, "eric", "Changed before its close: "+c.name, "task", "3", "desc", []string{"discovered-from:" + h.source()})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Queue(h.ctx, h.r, id, ""); err != nil { // the lead's request, and a state
				t.Fatal(err)
			}
			all, err := h.bd.ListFull(h.ctx, "open,in_progress,blocked,deferred", "")
			if err != nil {
				t.Fatal(err)
			}
			in := contract.RefineInput{Backlog: pipeline.Backlog(all)}
			out := contract.Refine{Moves: []contract.Move{{ID: id, Action: "close", Reason: "a duplicate"}}}
			if err := out.Check(in); err != nil {
				t.Fatalf("Check: %v", err)
			}
			var changed *beads.Bead
			h.setBD(&changedAfterShow{beadStore: h.bd, change: func() {
				if err := h.bd.Update(h.ctx, id, "eric", c.change); err != nil {
					t.Error(err)
				}
				changed = h.show(id)
			}})
			defer h.setBD(h.bd)
			_, rw := h.d.applyRefine(h.ctx, h.r, h.d.Now, "r-close-"+c.name, in, out, "claude:sonnet", "s-1")

			b := h.show(id)
			if changed == nil {
				t.Fatal("the bead was not changed before the write")
			}
			if b.Status != changed.Status || b.Assignee != changed.Assignee || b.CloseReason != "" || !b.Has(pipeline.QueueRequest) ||
				!slices.Equal(b.Labels, changed.Labels) || !reflect.DeepEqual(b.Metadata, changed.Metadata) {
				t.Errorf("after the refused close: %s, assignee %q, labels %v, metadata %s\nwant it as the other writer left it: %s, assignee %q, labels %v, metadata %s",
					b.Status, b.Assignee, b.Labels, b.Metadata, changed.Status, changed.Assignee, changed.Labels, changed.Metadata)
			}
			for _, r := range h.records(id) {
				if r.Skill == runrec.SkillRefine {
					t.Errorf("a refinement record was written: %+v", r)
				}
			}
			if len(rw.writes) != 0 || !rw.outdated {
				t.Errorf("round writes %+v, want none and the round outdated", rw)
			}
		})
	}
}

// A refinement write is guarded on the bead as read, unassigned, and carries
// the decided text, status and label changes.
func TestRefineUpdateGuards(t *testing.T) {
	cur := &beads.Bead{ID: "b-1", Status: beads.StatusOpen, Revision: "rev-1", Priority: 1}
	w, err := pipeline.RefineMove(cur, pipeline.State{}, contract.Move{ID: "b-1", Action: "ready", Spec: &contract.Respec{
		Title: "t", Description: "d", Criteria: []string{"c"}, Design: "Out of scope: x", Size: "s", Rating: contract.Rating{Urgent: "no"}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	u := refineUpdate(cur, w)
	if u.IfStatus != beads.StatusOpen || u.IfRevision != "rev-1" || u.IfAssignee == nil || *u.IfAssignee != "" {
		t.Errorf("guards: status %q revision %q assignee %v, want open, rev-1 and unassigned", u.IfStatus, u.IfRevision, u.IfAssignee)
	}
	want := beads.Text{Title: "t", Description: "d", Acceptance: w.Text.Acceptance, Design: "Out of scope: x", Priority: 1}
	if u.Text == nil || *u.Text != want {
		t.Errorf("text %+v, want %+v", u.Text, want)
	}
	if u.Status != w.Status || !slices.Equal(u.Add, w.Add) || !slices.Equal(u.Remove, w.Remove) || u.Assignee != nil || u.State != nil || u.Priority != nil {
		t.Errorf("update %+v, want the decision's status and labels alone: %+v", u, w)
	}
}

type rejectedClaim struct {
	beadStore
	attempted string
}

func (s *rejectedClaim) Claim(_ context.Context, id, _ string) error {
	s.attempted = id
	return beads.ErrGuard
}

func TestE2ERefineAfterBuildAttempt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rejectClaim bool
		model       string
		wantWait    bool
	}{
		{name: "claim failed", rejectClaim: true},
		{name: "launch failed", model: "missing:model-x"},
		{name: "slot filled", model: "claude:claude-sonnet-5-5", wantWait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 1, false)
			id := h.bead("Build", "a.txt", "a\n")
			store := &rejectedClaim{beadStore: h.bd}
			if tc.rejectClaim {
				h.setBD(store)
			} else {
				h.setImplement(config.ModelList{tc.model})
			}
			if _, err := RequestRefine(h.d.Control, h.r); err != nil {
				t.Fatal(err)
			}

			h.tick()
			h.waitRefine()
			if tc.rejectClaim {
				if store.attempted != id {
					t.Fatalf("claim attempted for %q, want %q", store.attempted, id)
				}
			} else if h.d.lastStarts()[tc.model].IsZero() {
				t.Errorf("model rotation missed %s", tc.model)
			}
			waited := len(h.refineEvents(events.RefineWaited))
			started := h.refineEvents(events.RefineStarted)
			if tc.wantWait {
				if waited != 1 || len(started) != 0 {
					t.Errorf("filled slot: waited %d, started %v", waited, started)
				}
			} else if waited != 0 || len(started) != 1 || started[0].Detail != "" {
				t.Errorf("free slot: waited %d, started %v, want one uncontested round", waited, started)
			}
		})
	}
}

// A manual request the dispatcher cannot clear waits: no round starts from
// it, so it cannot spend a run every tick. Once the control file can be
// written again it starts one round, and only one.
func TestE2ERefineWaitsToClearItsRequest(t *testing.T) {
	h := newHarness(t, 2, false)
	rounds := 0
	h.be.refine = func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		rounds++
		return refineResult(contract.Refine{})
	}
	h.tick()
	h.waitRefine()
	if rounds != 1 {
		t.Fatalf("%d automatic rounds, want 1", rounds)
	}
	if _, err := RequestRefine(h.d.Control, h.r); err != nil {
		t.Fatal(err)
	}
	tmp := string(h.d.Control) + ".tmp"
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if n := len(h.refineEvents(events.RefineStarted)); n != 1 || rounds != 1 {
		t.Fatalf("%d starts and %d runs with the request not cleared, want 1 and 1", n, rounds)
	}
	if c, _ := h.d.Control.Load(); !slices.Equal(c.Refine, []string{controlKey(h.r)}) {
		t.Errorf("requests = %v, want the one still pending", c.Refine)
	}
	if log := h.out.String(); !strings.Contains(log, "clear the forced refinement request: ") || !strings.Contains(log, tmp) {
		t.Errorf("the write error is not logged:\n%s", log)
	}
	if h.ws.exists(planningWS(h.r)) {
		t.Error("the workspace of the round that did not start is left")
	}

	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	h.until("the waiting round", 5, func() bool { h.waitRefine(); return rounds == 2 })
	if c, _ := h.d.Control.Load(); len(c.Refine) != 0 {
		t.Errorf("request not cleared: %v", c.Refine)
	}
	for range 3 {
		h.tick()
		h.waitRefine()
	}
	if n := len(h.refineEvents(events.RefineStarted)); n != 2 || rounds != 2 {
		t.Errorf("%d starts and %d runs, want 2 and 2: the request was used more than once", n, rounds)
	}
}

// A round whose start cannot be recorded does not run, and puts its cleared
// request back for a later tick, next to what else the control file holds.
func TestE2ERefineRestoresItsRequestWhenTheStartIsNotRecorded(t *testing.T) {
	h := newHarness(t, 2, false)
	rounds := 0
	h.be.refine = func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
		rounds++
		return refineResult(contract.Refine{})
	}
	h.tick()
	h.waitRefine()
	if rounds != 1 {
		t.Fatalf("%d automatic rounds, want 1", rounds)
	}
	const elsewhere = "/elsewhere"
	own := controlKey(h.r)
	tmp := string(h.d.Control) + ".tmp"
	for _, tc := range []struct {
		name string
		// cleared runs between the clear and the start's write.
		cleared     func(t *testing.T)
		wantRefine  []string
		wantRestore bool // the restoration fails, and says so
	}{
		{name: "restored", cleared: func(*testing.T) {}, wantRefine: []string{elsewhere, own}},
		{name: "a fresh request is kept once", cleared: func(t *testing.T) {
			if _, err := h.d.Control.Update(func(c *config.Control) { refineRequests.add(c, h.r) }); err != nil {
				t.Error(err)
			}
		}, wantRefine: []string{elsewhere, own}},
		{name: "the restoration fails", cleared: func(t *testing.T) {
			if err := os.Mkdir(tmp, 0o755); err != nil {
				t.Error(err)
			}
		}, wantRefine: []string{elsewhere}, wantRestore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl, err := h.d.Control.Update(func(c *config.Control) {
				c.Refine = []string{elsewhere, own}
				c.Audit = []string{elsewhere}
			})
			if err != nil {
				t.Fatal(err)
			}
			due := h.d.refineDue(h.ctx, h.r, ctrl, true)
			if due == nil || !due.forced {
				t.Fatalf("the request made no forced round due: %+v", due)
			}
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			restore := blockJournal(t, h.r)
			fired := false
			h.d.SetNow(func() time.Time {
				if c, err := h.d.Control.Load(); err == nil && !fired && !slices.Contains(c.Refine, own) {
					fired = true
					cancel()
					tc.cleared(t)
				}
				return time.Now()
			})
			logged := len(h.out.String())
			h.d.maybeRefine(ctx, h.r, due, "")
			h.d.SetNow(nil)
			restore()
			if tc.wantRestore {
				if err := os.Remove(tmp); err != nil {
					t.Fatal(err)
				}
			}
			log := h.out.String()[logged:]

			if !fired {
				t.Fatal("the request was not cleared before the start was recorded")
			}
			if n := len(h.d.planningRuns()); n != 0 || rounds != 1 {
				t.Errorf("%d planning runs and %d agent runs with the start not recorded, want 0 and 1", n, rounds)
			}
			if n := len(h.refineEvents(events.RefineStarted)); n != 1 {
				t.Errorf("%d starts in the journal, want 1", n)
			}
			if h.ws.exists(planningWS(h.r)) {
				t.Error("the workspace of the round that did not start is left")
			}
			if !strings.Contains(log, "record "+events.RefineStarted) {
				t.Errorf("the failed start is not logged:\n%s", log)
			}
			if got := strings.Contains(log, "restore the forced refinement request: "); got != tc.wantRestore {
				t.Errorf("restoration failure logged = %t, want %t:\n%s", got, tc.wantRestore, log)
			}
			c, err := h.d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(c.Refine, tc.wantRefine) {
				t.Errorf("requests = %v, want %v", c.Refine, tc.wantRefine)
			}
			if !slices.Equal(c.Audit, []string{elsewhere}) {
				t.Errorf("audit requests = %v, want [%s]", c.Audit, elsewhere)
			}
		})
	}
}

// A round that displaced a build for its turn and then cannot clear its
// request gives the turn back: the build starts while the request waits.
func TestE2ERefineThatCannotClearItsRequestLetsBuildsStart(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Build", "a.txt", "a\n")
	if err := h.r.Log.Add(events.Event{Event: events.RefineWaited}); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestRefine(h.d.Control, h.r); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(string(h.d.Control)+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.waitRefine()
	if n := len(h.records(id)); n != 0 {
		t.Fatalf("%d runs of the build on the round's turn, want it displaced", n)
	}
	h.until("the displaced build", 3, func() bool { h.waitRefine(); return len(h.records(id)) > 0 })
	if n := len(h.refineEvents(events.RefineStarted)); n != 0 {
		t.Errorf("%d rounds started with the request not cleared, want 0", n)
	}
	if c, _ := h.d.Control.Load(); !slices.Equal(c.Refine, []string{controlKey(h.r)}) {
		t.Errorf("requests = %v, want the one still pending", c.Refine)
	}
}

// A round that displaced a build for its turn and then cannot get its
// workspace gives the turn back, however often the workspace fails: the
// build starts while the round waits.
func TestE2ERefineWithoutAWorkspaceLetsBuildsStart(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Build", "a.txt", "a\n")
	if err := h.r.Log.Add(events.Event{Event: events.RefineWaited}); err != nil {
		t.Fatal(err)
	}
	prepares := 0
	h.ws.failClone = func(ws string) error {
		if ws != planningWS(h.r) {
			return nil
		}
		prepares++
		return errors.New("no planning workspace")
	}
	h.tick()
	h.waitRefine()
	if n := len(h.records(id)); n != 0 || prepares != 1 {
		t.Fatalf("%d runs of the build and %d workspaces tried on the round's turn, want the build displaced by 1", n, prepares)
	}
	h.buildTakesTheNextSlot(id, 1)
	if prepares < 2 {
		t.Errorf("%d workspaces tried, want the round to keep failing while the build starts", prepares)
	}
}

// buildTakesTheNextSlot ticks once and checks that build id, not a round,
// took the contested slot, after waited earlier turns of builds.
func (h *harness) buildTakesTheNextSlot(id string, waited int) {
	h.t.Helper()
	h.tick()
	h.waitRefine()
	if n := len(h.refineEvents(events.RefineWaited)); n != waited+1 {
		h.t.Errorf("%d turns of builds recorded, want %d: the build did not take the next contested slot\n%s", n, waited+1, h.out.String())
	}
	if n := len(h.refineEvents(events.RefineStarted)); n != 0 {
		h.t.Errorf("%d rounds started on the build's turn, want 0", n)
	}
	h.until("the build's run", 3, func() bool { h.waitRefine(); return len(h.records(id)) > 0 })
}

// A due round that cannot start passes on the turn it displaced a build
// for, and only that one: a round that took no contested slot leaves the
// turn where it was.
func TestRefineThatCannotStartPassesItsTurn(t *testing.T) {
	for _, fault := range []string{"workspace", "journal"} {
		for _, tc := range []struct {
			name     string
			took     pipeline.SlotTurn
			wantTurn pipeline.SlotTurn
		}{
			{name: "its turn", took: pipeline.TurnRefine, wantTurn: pipeline.TurnRefine},
			{name: "no contested slot", wantTurn: pipeline.TurnBuild},
		} {
			t.Run(fault+"/"+tc.name, func(t *testing.T) {
				h := newHarness(t, 1, false)
				id := h.bead("Build", "a.txt", "a\n")
				if err := h.r.Log.Add(events.Event{Event: events.RefineWaited}); err != nil {
					t.Fatal(err)
				}
				ctrl, err := h.d.Control.Load()
				if err != nil {
					t.Fatal(err)
				}
				due := h.d.refineDue(h.ctx, h.r, ctrl, true)
				if due == nil || !due.room || due.turn != pipeline.TurnBuild {
					t.Fatalf("no round with room due after a build's turn: %+v", due)
				}
				restore := func() { h.ws.failClone = nil }
				if fault == "journal" {
					restore = blockJournal(t, h.r)
				} else {
					h.ws.failClone = func(string) error { return errors.New("no planning workspace") }
				}
				h.d.maybeRefine(h.ctx, h.r, due, tc.took)
				restore()

				if n := len(h.d.planningRuns()); n != 0 {
					t.Fatalf("%d planning runs, want the round not started", n)
				}
				if fault == "journal" && h.ws.exists(planningWS(h.r)) {
					t.Error("the workspace of the round that did not start is left")
				}
				last, err := h.d.lastRefine(h.r)
				if err != nil {
					t.Fatal(err)
				}
				if last.Turn != tc.wantTurn {
					t.Errorf("turn = %q, want %q", last.Turn, tc.wantTurn)
				}
				if tc.took != pipeline.TurnRefine {
					return
				}
				h.buildTakesTheNextSlot(id, 1)
			})
		}
	}
}
