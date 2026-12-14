package dispatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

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

// refined is the update refineUpdate gives for move m on cur, with no state,
// which must be allowed. Its Remove is cut to the labels cur carries.
func refined(t *testing.T, cur *beads.Bead, m contract.Move) beads.Update {
	t.Helper()
	u, _, err := refineUpdate(cur, pipeline.State{}, m, false)
	if err != nil {
		t.Fatal(err)
	}
	u.Remove = slices.DeleteFunc(u.Remove, func(l string) bool { return !cur.Has(l) })
	return u
}

// A refinement spec sets or clears tier:advanced along with the size.
// (TestRefineUpdateRating covers the rating's labels.)
func TestRefineUpdateTier(t *testing.T) {
	spec := func(adv bool) *contract.Respec {
		return &contract.Respec{Title: "t", Description: "d", Design: "Advanced: x", Size: "s", Advanced: adv, Rating: contract.Rating{Urgent: "no"}}
	}
	for _, c := range []struct {
		name        string
		labels      []string
		advanced    bool
		add, remove []string
	}{
		{"marks it", nil, true, []string{"size:s", beads.TierAdvanced}, nil},
		{"clears it", []string{"size:m", beads.TierAdvanced}, false, []string{"size:s"}, []string{"size:m", beads.TierAdvanced}},
		{"leaves an unmarked bead", nil, false, []string{"size:s"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beads.Bead{ID: "b-1", Status: "open", Labels: append([]string{pipeline.UrgentNo}, c.labels...)} // rated already
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: spec(c.advanced)})
			if !slices.Equal(u.Add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", u.Add, u.Remove, c.add, c.remove)
			}
		})
	}
}

// Reshaping a retro bead keeps the retro's trail, so the next retro still
// finds it; another bead's description is the spec's alone.
func TestRefineUpdateKeepsRetroTrail(t *testing.T) {
	trail := "Items: f-1\n\n<!-- factory-retro key=loops at=2026-12-04T18:00:00Z -->"
	spec := &contract.Respec{Title: "t", Description: "You get: x.", Size: "s", Rating: contract.Rating{Urgent: "no"}}
	for _, c := range []struct {
		name   string
		labels []string
		want   string
	}{
		{"retro bead", []string{pipeline.RetroLabel}, "You get: x.\n\nItems: f-1\n<!-- factory-retro key=loops at=2026-12-04T18:00:00Z -->"},
		{"other bead", nil, "You get: x."},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beads.Bead{ID: "b-1", Status: "open", Description: "## Problem\np\n\n" + trail, Labels: c.labels}
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "ready", Spec: spec})
			if u.Text == nil || u.Text.Description != c.want {
				t.Errorf("description %q, want %q", u.Text.Description, c.want)
			}
			if rbs, _ := pipeline.RetroBeads([]beads.Bead{{ID: "b-1", Status: "open", Description: u.Text.Description}}, nil); c.labels != nil && (len(rbs) != 1 || rbs[0].Key != "loops") {
				t.Errorf("the shaped bead is not the retro's any more: %+v", rbs)
			}
		})
	}
}

// An update move's risks replace the bead's: it adds the label for each one
// named and removes any other risk label.
func TestRefineUpdateRisks(t *testing.T) {
	spec := func(risks ...string) *contract.Respec {
		return &contract.Respec{Title: "t", Description: "d", Size: "s", Risks: risks, Rating: contract.Rating{Urgent: "no"}}
	}
	for _, c := range []struct {
		name        string
		labels      []string
		risks       []string
		add, remove []string
	}{
		{"ci-workflows adds allow:github", nil, []string{"ci-workflows"}, []string{"size:s", beadtype.AllowWorkflows}, nil},
		{"other risk adds risk: label", nil, []string{"security"}, []string{"size:s", "risk:security"}, nil},
		{"multiple risks", nil, []string{"ci-workflows", "stored-data"}, []string{"size:s", beadtype.AllowWorkflows, "risk:stored-data"}, nil},
		{"a risk no longer named comes off", []string{beadtype.AllowWorkflows, "risk:security"}, []string{"security"}, []string{"size:s"}, []string{beadtype.AllowWorkflows}},
		{"none named: all come off", []string{beadtype.AllowWorkflows, "risk:security"}, nil, []string{"size:s"}, []string{beadtype.AllowWorkflows, "risk:security"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beads.Bead{ID: "b-1", Status: "open", Labels: append([]string{pipeline.UrgentNo}, c.labels...)} // rated already
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: spec(c.risks...)})
			if !slices.Equal(u.Add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", u.Add, u.Remove, c.add, c.remove)
			}
		})
	}
}

// A risk the spec has as covered by its goal is marked covered; one it now
// leaves to the lead loses the mark, and one it drops loses the approval too.
func TestRefineUpdateCovered(t *testing.T) {
	design := contract.CoveredRisks{{Risk: "design", Quote: "restructure code"}}
	for _, c := range []struct {
		name        string
		labels      []string
		risks       []string
		covered     contract.CoveredRisks
		add, remove []string
	}{
		{"covered", nil, nil, design, []string{"size:s", "risk:design", "covered:design"}, nil},
		{"beside one for the lead", nil, []string{"dependency"}, design, []string{"size:s", "risk:dependency", "risk:design", "covered:design"}, nil},
		{"no longer covered: the lead's to allow", []string{"risk:design", "covered:design"}, []string{"design"}, nil, []string{"size:s"}, []string{"covered:design"}},
		{"no longer named", []string{"risk:design", "covered:design"}, nil, nil, []string{"size:s"}, []string{"risk:design", "covered:design"}},
		{"approved, now covered: the approval was for the old spec", []string{"risk:design", "approved:design"}, nil, design, []string{"size:s", "covered:design"}, []string{"approved:design"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beads.Bead{ID: "b-1", Status: "open", Labels: append([]string{pipeline.UrgentNo, "goal:sound-code"}, c.labels...)}
			sp := &contract.Respec{Title: "t", Description: "d", Size: "s", Risks: c.risks, Covered: c.covered, Rating: contract.Rating{Urgent: "no", Goal: "sound-code"}}
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: sp})
			if !slices.Equal(u.Add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", u.Add, u.Remove, c.add, c.remove)
			}
		})
	}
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

// A spec's rating replaces the bead's urgency and goal labels.
func TestRefineUpdateRating(t *testing.T) {
	for _, c := range []struct {
		name        string
		labels      []string
		rating      contract.Rating
		add, remove []string
	}{
		{"rates an unrated bead", []string{"size:s"}, contract.Rating{Urgent: "no", Goal: "export"}, []string{pipeline.UrgentNo, pipeline.GoalPrefix + "export"}, nil},
		{"rerates", []string{"size:s", pipeline.UrgentNo, pipeline.GoalPrefix + "export"}, contract.Rating{Urgent: "yes"},
			[]string{pipeline.UrgentYes}, []string{pipeline.UrgentNo, pipeline.GoalPrefix + "export"}},
		{"keeps it", []string{"size:s", pipeline.UrgentNo}, contract.Rating{Urgent: "no"}, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beads.Bead{ID: "b-1", Status: "open", Labels: c.labels}
			u := refined(t, cur, contract.Move{ID: "b-1", Action: "update", Spec: &contract.Respec{Title: "t", Description: "d", Size: "s", Rating: c.rating}})
			add := slices.DeleteFunc(slices.Clone(u.Add), func(l string) bool { return l == "size:s" })
			if !slices.Equal(add, c.add) || !slices.Equal(u.Remove, c.remove) {
				t.Errorf("add %v remove %v, want add %v remove %v", add, u.Remove, c.add, c.remove)
			}
		})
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

// Each refinement move takes its status and lifecycle labels from the move
// table, which refuses a move the bead's state does not allow.
func TestRefineUpdateMoves(t *testing.T) {
	spec := &contract.Respec{Title: "t", Description: "d", Criteria: []string{"c"}, Design: "Out of scope: x", Size: "s", Rating: contract.Rating{Urgent: "no"}}
	risky, approved := beadtype.RiskLabel("security"), beadtype.ApprovedLabel("security")
	for _, c := range []struct {
		name     string
		status   string
		labels   []string
		state    pipeline.State
		move     contract.Move
		closable bool
		refused  bool
		want     string // the status after
		has, not []string
	}{
		{name: "ready", status: beads.StatusOpen, move: contract.Move{Action: "ready", Spec: spec}, want: beads.StatusOpen,
			has: []string{beads.Ready, pipeline.Refined, "size:s", pipeline.UrgentNo}},
		{name: "ready from Later", status: beads.StatusDeferred, labels: []string{pipeline.RefineSent}, move: contract.Move{Action: "ready", Spec: spec},
			want: beads.StatusOpen, has: []string{beads.Ready, pipeline.Refined, pipeline.RefineSent}},
		{name: "ready dropping a risk drops its approval", status: beads.StatusOpen, labels: []string{beads.Ready, risky, approved},
			move: contract.Move{Action: "ready", Spec: spec}, want: beads.StatusOpen, has: []string{beads.Ready, pipeline.Refined}, not: []string{risky, approved}},
		{name: "ready keeping an edited risk drops its approval", status: beads.StatusOpen, labels: []string{beads.Ready, risky, approved},
			move: contract.Move{Action: "ready", Spec: &contract.Respec{Title: "t", Description: "d", Size: "s", Risks: []string{"security"}, Rating: contract.Rating{Urgent: "no"}}},
			want: beads.StatusOpen, has: []string{beads.Ready, pipeline.Refined, risky}, not: []string{approved}},
		{name: "ready on a bead the lead set aside", status: beads.StatusDeferred, labels: []string{beads.SetAside}, move: contract.Move{Action: "ready", Spec: spec}, refused: true},
		{name: "ready after a failed replan", status: beads.StatusOpen, state: pipeline.State{ReplanFailed: "no plan"}, move: contract.Move{Action: "ready", Spec: spec}, refused: true},
		{name: "plan", status: beads.StatusOpen, labels: []string{beads.Ready}, move: contract.Move{Action: "plan"}, want: beads.StatusOpen,
			has: []string{beads.Replan, pipeline.RefineSent}, not: []string{beads.Ready}},
		{name: "plan from Later", status: beads.StatusDeferred, move: contract.Move{Action: "plan"}, want: beads.StatusOpen, has: []string{beads.Replan, pipeline.RefineSent}},
		{name: "plan on a shaped bead", status: beads.StatusOpen, labels: []string{beads.Ready, pipeline.Refined}, move: contract.Move{Action: "plan"}, refused: true},
		{name: "defer", status: beads.StatusOpen, labels: []string{beads.Ready}, move: contract.Move{Action: "defer"}, want: beads.StatusDeferred, has: []string{beads.Ready}},
		{name: "defer clears a queue request", status: beads.StatusOpen, labels: []string{pipeline.QueueRequest}, move: contract.Move{Action: "defer"},
			want: beads.StatusDeferred, not: []string{pipeline.QueueRequest}},
		{name: "defer in Later", status: beads.StatusDeferred, move: contract.Move{Action: "defer"}, refused: true},
		{name: "close", status: beads.StatusDeferred, labels: []string{beads.Ready, "size:s"}, move: contract.Move{Action: "close", Reason: " repeats t-1 "}, closable: true,
			want: beads.StatusClosed, has: []string{"size:s"}, not: []string{beads.Ready}},
		{name: "close what is not refinement's to close", status: beads.StatusOpen, move: contract.Move{Action: "close", Reason: "why"}, refused: true},
		{name: "update", status: beads.StatusDeferred, labels: []string{beads.Ready, risky, approved}, move: contract.Move{Action: "update", Spec: spec},
			want: beads.StatusDeferred, has: []string{beads.Ready, "size:s"}, not: []string{risky, approved, pipeline.Refined}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur := &beads.Bead{ID: "b-1", Status: c.status, Labels: c.labels}
			u, _, err := refineUpdate(cur, c.state, c.move, c.closable)
			if c.refused {
				if err == nil {
					t.Fatalf("allowed: %+v", u)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if u.IfStatus != c.status || u.IfAssignee == nil || *u.IfAssignee != "" {
				t.Errorf("guards: status %q assignee %v, want %q and unassigned", u.IfStatus, u.IfAssignee, c.status)
			}
			after := *cur
			if u.Status != "" {
				after.Status = u.Status
			}
			after.Labels = append(slices.DeleteFunc(slices.Clone(cur.Labels), func(l string) bool { return slices.Contains(u.Remove, l) }), u.Add...)
			if after.Status != c.want {
				t.Errorf("status %q, want %q", after.Status, c.want)
			}
			for _, l := range c.has {
				if !after.Has(l) {
					t.Errorf("%s is missing: %v", l, after.Labels)
				}
			}
			for _, l := range c.not {
				if after.Has(l) {
					t.Errorf("%s is still on: %v", l, after.Labels)
				}
			}
		})
	}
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
