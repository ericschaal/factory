package dispatch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

func readyBead(key, title string) contract.PlannedBead {
	return contract.PlannedBead{Key: key, Title: title, Type: "task", Description: "why it matters", Criteria: []string{"it works"},
		Design: "x.go. Out of scope: the rest.", Size: "s", Priority: 2, Deps: []string{}, Ready: true}
}

// apply checks and applies a plan as factory beads apply does, and returns
// the open and deferred beads' ids by title.
func (h *harness) apply(p contract.Plan) (map[string]string, error) {
	h.t.Helper()
	raw, _ := json.Marshal(p)
	p, err := CheckPlan(h.ctx, h.r, raw)
	if err != nil {
		return nil, err
	}
	if _, err := ApplyPlan(h.ctx, h.r, p, "opus", "interactive"); err != nil {
		h.t.Fatal(err)
	}
	ids := map[string]string{}
	all, _ := h.bd.List(h.ctx, "open,deferred", "")
	for _, b := range all {
		ids[b.Title] = b.ID
	}
	return ids, nil
}

// refine marks bead id refined, as refinement does when it shapes it.
func (h *harness) refine(id string) {
	h.t.Helper()
	if err := h.bd.Update(h.ctx, id, pipeline.ActorRefine, beads.Update{Add: []string{pipeline.Refined}}); err != nil {
		h.t.Fatal(err)
	}
}

// stages are the bead's stage labels.
func stages(b *beads.Bead) []string {
	return slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return !strings.HasPrefix(l, "stage:") })
}

func TestE2EApplyAnswersPlanningQuestion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		addDep bool
	}{
		{name: "answer"},
		{name: "answer with dependency", addDep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 0, false)
			old := asking("x", "Export history")
			dep := readyBead("d", "Collect history")
			ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{old, dep}})
			if err != nil {
				t.Fatal(err)
			}
			update := readyBead("x", "Export history as CSV")
			update.ID = ids[old.Title]
			update.Description = "Use CSV so the history opens in a spreadsheet."
			if tc.addDep {
				update.Deps = []string{ids[dep.Title]}
			}
			if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{update}}); err != nil {
				t.Fatal(err)
			}
			b, state, err := h.r.read(h.ctx, update.ID)
			if err != nil {
				t.Fatal(err)
			}
			if b.Title != update.Title || b.Description != update.Description || !b.Has(beads.Ready) || len(state.Planning) != 0 {
				t.Fatalf("changed bead %+v, questions %+v", b, state.Planning)
			}
			if tc.addDep && !slices.Contains(b.Dependencies, beads.Dep{DependsOn: ids[dep.Title], Type: "blocks"}) {
				t.Errorf("missing dependency on %s in %v", ids[dep.Title], b.Dependencies)
			}
		})
	}
}

// Filing never queues: what apply files or changes waits in the Backlog
// with no stage, marked ready when it meets the bar, and no run takes it.
func TestE2EApplyFilesIntoBacklog(t *testing.T) {
	h := newHarness(t, 1, true)
	old, _ := h.bd.Create(h.ctx, "eric", "Old idea", "task", "3", "rough", nil)
	g := readyBead("g", "Changed idea")
	g.ID = old
	later := asking("l", "Ready later")
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A"), g, later}})
	if err != nil {
		t.Fatal(err)
	}
	for title, ready := range map[string]bool{"New A": true, "Changed idea": true, "Ready later": false} {
		b := h.show(ids[title])
		if b.Has(beadtype.SourceLabel(beadtype.Planned)) != (b.ID != old) || b.Stage() != "" || b.Has(beads.Ready) != ready {
			t.Errorf("%s: labels %v, want no stage and ready %v", title, b.Labels, ready)
		}
	}
	h.tick()
	if b := h.show(ids["New A"]); b.Assignee != "" || b.Status != "open" {
		t.Errorf("a run took a Backlog bead: %+v", b)
	}
	// Refinement shapes the ready beads first: none waits on the lead yet.
	if st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now()); strings.Contains(st, "ready in the Backlog") ||
		!strings.Contains(st, "1 bead(s) with no stage, waiting for planning") {
		t.Errorf("status:\n%s", st)
	}
	// Changed back to not ready, it is not ready any more.
	g.Ready, g.Questions = false, []contract.Question{csvOrJSON}
	if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{g}}); err != nil {
		t.Fatal(err)
	}
	if b := h.show(old); b.Has(beads.Ready) {
		t.Errorf("changed not ready: %v", b.Labels)
	}
	if out, err := ReadyBeads(h.ctx, h.r); err != nil || !strings.Contains(out, ids["New A"]) || strings.Contains(out, old) {
		t.Errorf("ready beads: %q, %v", out, err)
	}
}

func TestE2EReadyBeads(t *testing.T) {
	h := newHarness(t, 0, false)
	create := func(title, status string, labels ...string) string {
		t.Helper()
		id, err := h.bd.Create(h.ctx, "eric", title, "task", "2", "why", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: status, Add: append(labels, beads.Ready)}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	create("Set aside", beads.StatusOpen, beadtype.SetAside)
	create("Set aside for later", beads.StatusDeferred, beadtype.SetAside)
	create("Drop requested", beads.StatusOpen, beadtype.DropRequested)
	create("Refined, then deferred", beads.StatusDeferred, pipeline.Refined)
	if out, err := ReadyBeads(h.ctx, h.r); err != nil || out != "" {
		t.Fatalf("ReadyBeads with none eligible = %q, %v, want an empty string", out, err)
	}

	want := [][]string{
		{create("Eligible now", beads.StatusOpen, beadtype.RiskLabel("deletes-data")), "Eligible now", "deletes data"},
		{create("Eligible later", beads.StatusDeferred), "Eligible later", "-"},
	}
	out, err := ReadyBeads(h.ctx, h.r)
	if err != nil {
		t.Fatal(err)
	}
	var got [][]string
	for _, line := range strings.Split(out, "\n") {
		if row, ok := strings.CutPrefix(line, "  "); ok {
			got = append(got, regexp.MustCompile(` {2,}`).Split(row, -1))
		}
	}
	slices.SortFunc(got, slices.Compare)
	slices.SortFunc(want, slices.Compare)
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("ReadyBeads rows = %q, want %q", got, want)
	}
}

// The lead drops a bead that was never queued: it closes, and is no
// longer ready.
func TestE2EDropBacklogBead(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["New A"]
	if _, err := Drop(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	h.until("the bead closed", 5, h.closed(id))
	if b := h.show(id); b.Has(beads.Ready) {
		t.Errorf("a dropped bead is still ready: %v", b.Labels)
	}
}

// The planner files through the door: the same check and filing as apply,
// into the Backlog.
func TestE2EDoorFiles(t *testing.T) {
	h := newHarness(t, 0, true)
	s, err := Door(h.r, "claude:claude-opus-5-5", nil)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.Connect(h.ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(h.ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	file := func(p contract.Plan) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(h.ctx, &mcp.CallToolParams{Name: "file_beads", Arguments: p})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	bad := readyBead("b", "Bad")
	bad.Deps = []string{"nope"}
	if text, failed := file(contract.Plan{Beads: []contract.PlannedBead{bad}}); !failed || !strings.Contains(text, "nothing was written") {
		t.Errorf("a bad plan: %q, failed %v", text, failed)
	}
	if text, failed := file(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A")}}); failed || !strings.Contains(text, "New A") {
		t.Fatalf("filing: %q", text)
	}
	all, _ := h.bd.List(h.ctx, "open", "")
	if len(all) != 1 || !all[0].Has(beadtype.SourceLabel(beadtype.Planned)) || all[0].Stage() != "" || !all[0].Has(beads.Ready) {
		t.Errorf("filed: %+v", all)
	}
}

// ApplyPlan prints plan lint warnings for beads whose description does not
// start with "You get:", and none for those that do.
func TestE2EApplyPlanLint(t *testing.T) {
	h := newHarness(t, 0, true)
	good := readyBead("good", "Good bead")
	good.Description = "You get: a clean description.\nWatch out: nothing notable.\n\nDetail."
	bad := readyBead("bad", "Bad bead")
	bad.Description = "Opens with internals."

	out, err := ApplyPlan(h.ctx, h.r, contract.Plan{Beads: []contract.PlannedBead{good, bad}}, "opus", "interactive")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `bad: description does not start with "You get:"`) {
		t.Errorf("expected lint warning for bad bead, got:\n%s", out)
	}
	if strings.Contains(out, `good: description does not start with "You get:"`) {
		t.Errorf("unexpected lint warning for good bead, got:\n%s", out)
	}
}

// Changing a bead that was discovered from another bead with a blocks
// dependency on that bead replaces the discovered-from link instead of
// failing, and changing it again leaves the blocks link as is.
func TestE2EApplyReplacesDiscoveredFromWithBlocks(t *testing.T) {
	h := newHarness(t, 0, true)
	source, err := h.bd.Create(h.ctx, "eric", "Source bead", "task", "2", "original work", nil)
	if err != nil {
		t.Fatal(err)
	}
	found, err := h.bd.Create(h.ctx, "eric", "Found while working", "task", "3", "discovered", []string{"discovered-from:" + source})
	if err != nil {
		t.Fatal(err)
	}
	g := readyBead("f", "Found while working")
	g.ID = found
	g.Deps = []string{source}
	if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{g}}); err != nil {
		t.Fatal(err)
	}
	checkBlocked := func(when string) {
		t.Helper()
		deps, err := h.bd.Deps(h.ctx, found)
		if err != nil {
			t.Fatalf("%s: deps: %v", when, err)
		}
		want := []beads.Dep{{DependsOn: source, Type: "blocks"}}
		if !slices.Equal(deps, want) {
			t.Errorf("%s: deps = %+v, want %+v", when, deps, want)
		}
		blocked, err := h.bd.Blocks(h.ctx, source)
		if err != nil {
			t.Fatalf("%s: blocks: %v", when, err)
		}
		if len(blocked) != 1 || blocked[0].ID != found {
			t.Errorf("%s: blocks(%s) = %+v, want [%s]", when, source, blocked, found)
		}
		if b := h.show(found); !b.Has(beads.Ready) {
			t.Errorf("%s: changed bead not ready: %v", when, b.Labels)
		}
	}
	checkBlocked("after replacing discovered-from")
	// Changing again when the blocks link already exists leaves it as is.
	if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{g}}); err != nil {
		t.Fatal(err)
	}
	checkBlocked("after changing again")
}

func TestCheckPlanParentDep(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bd")
	listed := `[{"id":"e-1","title":"An epic","status":"open","issue_type":"epic"},` +
		`{"id":"b-1","title":"Child bead","status":"open","issue_type":"task","parent":"e-1"},` +
		`{"id":"b-2","title":"Other bead","status":"open","issue_type":"task"}]`
	script := "#!/bin/sh\nif [ \"$1\" = kv ]; then echo '{\"found\":false}'; exit; fi\ncat <<'EOF'\n" + listed + "\nEOF\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}}
	cases := []struct {
		name string
		deps []string
		want string
	}{
		{name: "existing parent rejected", deps: []string{"e-1"}, want: "/beads/0/deps/0:"},
		{name: "unrelated bead accepted", deps: []string{"b-2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := readyBead("g", "Child bead")
			g.ID = "b-1"
			g.Deps = tc.deps
			err := checkPlan(t.Context(), r, contract.Plan{Beads: []contract.PlannedBead{g}}, "")
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("checkPlan() = %v, want nil", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("checkPlan() = %v, want %q", err, tc.want)
			}
		})
	}
}

// A change that makes a bead in Later ready takes it out of Later; one that
// leaves it not ready keeps it in Later (factory-bcuq).
func TestE2EApplyReadiesAParkedBead(t *testing.T) {
	h := newHarness(t, 0, true)
	for _, c := range []struct {
		name   string
		ready  bool
		status string
	}{
		{"made ready opens it", true, beads.StatusOpen},
		{"left not ready keeps it in Later", false, beads.StatusDeferred},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, err := h.bd.Create(h.ctx, "eric", "Later "+c.name, "task", "3", "rough", nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: beads.StatusDeferred}); err != nil {
				t.Fatal(err)
			}
			g := readyBead("p", "Later "+c.name)
			g.ID = id
			if !c.ready {
				g.Ready, g.Questions = false, []contract.Question{csvOrJSON}
			}
			if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{g}}); err != nil {
				t.Fatal(err)
			}
			if b := h.show(id); b.Status != c.status || b.Has(beads.Ready) != c.ready {
				t.Errorf("status %s, labels %v; want %s, ready %v", b.Status, b.Labels, c.status, c.ready)
			}
		})
	}
}

// A change that rewrites a shaped, approved bead's spec sends it back to
// Shaping and takes back the lead's approvals, in the same commit; one that
// changes nothing of the spec but its priority keeps both (factory-958r).
func TestE2EApplyRespecResetsShaping(t *testing.T) {
	h := newHarness(t, 0, true)
	for _, c := range []struct {
		name    string
		edit    func(*contract.PlannedBead)
		respecs bool
	}{
		{"design and criteria changed", func(b *contract.PlannedBead) {
			b.Design, b.Criteria = "y.go. Out of scope: the rest.", []string{"it works", "it also says why"}
		}, true},
		{"priority only", func(b *contract.PlannedBead) { b.Priority = 1 }, false},
		{"nothing changed", func(*contract.PlannedBead) {}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := readyBead("a", "Shaped "+c.name)
			a.Risks = []string{"design"}
			ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}})
			if err != nil {
				t.Fatal(err)
			}
			id := ids[a.Title]
			h.refine(id)
			if _, err := Approve(h.ctx, h.r, id, ""); err != nil {
				t.Fatal(err)
			}
			if b := h.show(id); !pipeline.Shaped(b) || !b.Has(beadtype.ApprovedLabel("design")) {
				t.Fatalf("before the change: %v", b.Labels)
			}
			a.ID = id
			c.edit(&a)
			if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}}); err != nil {
				t.Fatal(err)
			}
			b := h.show(id)
			if c.respecs {
				if pipeline.Shaped(b) || !pipeline.Unrefined(b) || b.Has(pipeline.Refined) || b.Has(beadtype.ApprovedLabel("design")) ||
					!b.Has(beadtype.RiskLabel("design")) {
					t.Errorf("after a change of its spec: %v, want ready and the risk, not refined nor approved", b.Labels)
				}
				if evs := slices.DeleteFunc(h.refineEvents(events.BeadRespecced), func(e events.Event) bool { return e.Bead != id }); len(evs) != 1 ||
					!strings.Contains(evs[0].Detail, pipeline.Refined) {
					t.Errorf("respec events: %+v", evs)
				}
				h.inRefinement(id, a)
				return
			}
			if !pipeline.Shaped(b) || !b.Has(beadtype.ApprovedLabel("design")) {
				t.Errorf("after a change that keeps its spec: %v, want refined and approved", b.Labels)
			}
		})
	}
}

// A change whose guarded write is refused writes none of it: the bead keeps
// its old spec, its checks and its approvals, so the same change applied
// again still sees the spec change and takes them back (factory-958r).
func TestE2EApplyRefusedChangeKeepsTheOldSpec(t *testing.T) {
	h := newHarness(t, 0, true)
	a := readyBead("a", "Held while changed")
	a.Risks = []string{"design"}
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids[a.Title]
	h.refine(id)
	if _, err := Approve(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	// A run holds it: the change's guard refuses the write.
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Assignee: beads.Ptr("a-run")}); err != nil {
		t.Fatal(err)
	}
	a.ID = id
	a.Design, a.Criteria = "y.go. Out of scope: the rest.", []string{"it works", "it also says why"}
	if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}}); err != nil {
		t.Fatal(err)
	}
	b := h.show(id)
	if b.Design != "x.go. Out of scope: the rest." || strings.Contains(b.AcceptanceCriteria, "says why") ||
		!b.Has(pipeline.Refined) || !b.Has(beadtype.ApprovedLabel("design")) {
		t.Fatalf("after a refused change: design %q, criteria %q, labels %v; want the old spec, refined and approved",
			b.Design, b.AcceptanceCriteria, b.Labels)
	}
	if evs := slices.DeleteFunc(h.refineEvents(events.BeadRespecced), func(e events.Event) bool { return e.Bead != id }); len(evs) != 0 {
		t.Errorf("a refused change logged a respec: %+v", evs)
	}
	// Free again, the same change writes the new spec and takes the checks back.
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Assignee: beads.Ptr("")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}}); err != nil {
		t.Fatal(err)
	}
	b = h.show(id)
	if b.Design != a.Design || !strings.Contains(b.AcceptanceCriteria, "says why") || pipeline.Shaped(b) || !pipeline.Unrefined(b) ||
		b.Has(beadtype.ApprovedLabel("design")) {
		t.Errorf("after the retry: design %q, criteria %q, labels %v; want the new spec, not refined nor approved",
			b.Design, b.AcceptanceCriteria, b.Labels)
	}
}

// inRefinement checks that bead id is in what the next refinement round is
// given, with pb's spec.
func (h *harness) inRefinement(id string, pb contract.PlannedBead) {
	h.t.Helper()
	all, err := h.bd.ListFull(h.ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		h.t.Fatal(err)
	}
	i := slices.IndexFunc(pipeline.Backlog(all), func(b contract.BacklogBead) bool { return b.ID == id })
	if i < 0 {
		h.t.Fatalf("%s is not in refinement's backlog", id)
	}
	if b := pipeline.Backlog(all)[i]; b.Design != pb.Design || b.Criteria != pb.Acceptance() {
		h.t.Errorf("refinement's backlog has design %q, criteria %q; want %q, %q", b.Design, b.Criteria, pb.Design, pb.Acceptance())
	}
}

// Refinement that shapes a bead while the planner changes its spec cannot
// slip its check in between the change's read and its write: the change waits
// for refinement's write, then sees the check and takes it back
// (factory-958r).
func TestE2EApplyChangeWaitsForRefinement(t *testing.T) {
	h := newHarness(t, 0, true)
	a := readyBead("a", "Changed while refined")
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids[a.Title]
	// Refinement is between its read and its write.
	unlock, err := h.r.lockBacklog(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.ID = id
	a.Design = "y.go. Out of scope: the rest."
	raw, _ := json.Marshal(contract.Plan{Beads: []contract.PlannedBead{a}})
	p, err := CheckPlan(h.ctx, h.r, raw)
	if err != nil {
		t.Fatal(err)
	}
	changed := make(chan error, 1)
	go func() {
		_, err := ApplyPlan(h.ctx, h.r, p, "opus", "interactive")
		changed <- err
	}()
	select {
	case err := <-changed:
		t.Fatalf("the change did not wait for refinement: %v", err)
	case <-time.After(2 * time.Second):
	}
	if b := h.show(id); b.Design != "x.go. Out of scope: the rest." {
		t.Errorf("the change wrote %q while refinement held the bead", b.Design)
	}
	h.refine(id) // refinement shapes the spec it read
	unlock()
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Design != a.Design || b.Has(pipeline.Refined) || pipeline.Shaped(b) {
		t.Errorf("after the change: design %q, labels %v; want the new design, not refined", b.Design, b.Labels)
	}
	h.inRefinement(id, a)
}

// A change that drops a risk from the spec takes the lead's approval of it
// off with it.
func TestE2EApplyDroppingARiskDropsItsApproval(t *testing.T) {
	h := newHarness(t, 0, true)
	a := readyBead("a", "Risky for now")
	a.Risks = []string{"design"}
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids[a.Title]
	h.refine(id)
	if _, err := Approve(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); !b.Has(beadtype.RiskLabel("design")) || !b.Has(beadtype.ApprovedLabel("design")) {
		t.Fatalf("before the change: %v", b.Labels)
	}
	a.ID, a.Risks = id, nil
	if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}}); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Has(beadtype.RiskLabel("design")) || b.Has(beadtype.ApprovedLabel("design")) || b.Has(pipeline.Refined) || !b.Has(beads.Ready) {
		t.Errorf("after the change: %v, want ready, with neither the risk, its approval nor refinement's check", b.Labels)
	}
}
