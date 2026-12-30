package dispatch

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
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

// Queueing is the lead's yes: a shaped bead takes its stage once, opens if
// deferred, and says the risks it allows; after that the planner cannot
// change it.
func TestE2ESelect(t *testing.T) {
	h := newHarness(t, 0, true)
	a := readyBead("a", "New A")
	a.Risks = []string{"dependency"}
	n := asking("n", "Not ready")
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a, n}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["New A"]
	h.refine(id)
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Status: "deferred"}); err != nil {
		t.Fatal(err)
	}
	out, err := Queue(h.ctx, h.r, id, "")
	if err != nil || !strings.Contains(out, "Allowed: it adds or upgrades a dependency") {
		t.Fatalf("queue: %q, %v", out, err)
	}
	b := h.show(id)
	if !slices.Equal(stages(b), []string{beads.StageImplement}) || b.Has(beads.Ready) || b.Status != "open" || !b.Has("risk:dependency") {
		t.Errorf("queued: %s %v", b.Status, b.Labels)
	}
	if c := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == "select" }); c != 1 {
		t.Errorf("%d select records, want 1", c)
	}
	if evs := h.refineEvents(events.BeadSelected); len(evs) != 1 {
		t.Errorf("%d bead.selected events, want 1", len(evs))
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err == nil || !strings.Contains(err.Error(), "already queued") {
		t.Errorf("second queue: %v", err)
	}
	if _, err := Queue(h.ctx, h.r, ids["Not ready"], ""); err == nil || !strings.Contains(err.Error(), "planner's questions") {
		t.Errorf("queue of a bead not ready: %v", err)
	}
	a.ID = id
	if _, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}}); err == nil || !strings.Contains(err.Error(), "was queued") {
		t.Errorf("change after queue: %v", err)
	}
}

// A bead that changed after the lead saw it on the board is refused, so a
// risk added since is never allowed unseen; the view of the bead as it is
// now queues it.
func TestE2ESelectRefusesAStaleView(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["New A"]
	h.refine(id)
	seen := pipeline.Hash(h.show(id))
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Add: []string{beadtype.RiskLabel("security")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Queue(h.ctx, h.r, id, seen); !errors.Is(err, pipeline.ErrStale) {
		t.Fatalf("queue of a stale view: %v", err)
	}
	if b := h.show(id); b.Stage() != "" {
		t.Errorf("a stale queue wrote a stage: %v", b.Labels)
	}
	if out, err := Queue(h.ctx, h.r, id, pipeline.Hash(h.show(id))); err != nil || !strings.Contains(out, "touches security") {
		t.Errorf("queue of the current view: %q, %v", out, err)
	}
}

// A shaped bead edited by hand in the Backlog until it no longer meets the
// bar cannot be queued.
func TestE2ESelectRechecksTheBar(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["New A"]
	h.refine(id)
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: []string{"size:s"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err == nil || !strings.Contains(err.Error(), "no size") {
		t.Errorf("queue: %v", err)
	}
	if b := h.show(id); b.Stage() != "" {
		t.Errorf("a refused queue wrote a stage: %v", b.Labels)
	}
}

// A bead that adopts a branch opens no PR when filed; queueing it adopts
// the branch and puts it at CI.
func TestE2ESelectAdopts(t *testing.T) {
	h := newHarness(t, 0, true)
	run(t, h.repo, "git", "checkout", "-q", "-b", "outside")
	writeFile(t, filepath.Join(h.repo, "o.txt"), "o\n")
	run(t, h.repo, "git", "add", "o.txt")
	run(t, h.repo, "git", "commit", "-qm", "feat: outside")
	run(t, h.repo, "git", "push", "-q", "origin", "outside")
	run(t, h.repo, "git", "checkout", "-q", "main")

	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("o", "Adopt it")},
		Adopt: &contract.Adopt{Branch: "outside", Key: "o"}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Adopt it"]
	if pr, _ := h.gh.FindPR(h.ctx, "outside"); pr != nil || h.show(id).Adopts() != "outside" || !h.show(id).Has(beadtype.SourceLabel(beadtype.Planned)) {
		t.Fatalf("filed: PR %+v, labels %v", pr, h.show(id).Labels)
	}
	if _, err := Queue(h.ctx, h.r, id, ""); err != nil {
		t.Fatal(err)
	}
	o := h.show(id)
	pr, _ := h.gh.FindPR(h.ctx, "outside")
	if o.Stage() != beads.StageCI || o.Adopts() != "" || pr == nil || !strings.Contains(pr.Body, "Bead: "+id) {
		t.Fatalf("queued: %v, PR %+v", o.Labels, pr)
	}
	if c := count(h.records(id), func(r runrec.Doc) bool { return r.Mode == "adopt" && r.PR == pr.URL && r.Head == pr.HeadRefOid }); c != 1 {
		t.Errorf("%d adopt records with the PR, want 1", c)
	}
}

// Queueing a bead whose branch's PR was closed meanwhile is refused and
// writes nothing; a transient error does too, and a later queue retries.
func TestE2ESelectAdoptPRClosed(t *testing.T) {
	h := newHarness(t, 0, true)
	run(t, h.repo, "git", "checkout", "-q", "-b", "gone")
	writeFile(t, filepath.Join(h.repo, "gone.txt"), "g\n")
	run(t, h.repo, "git", "add", "gone.txt")
	run(t, h.repo, "git", "commit", "-qm", "feat: gone")
	run(t, h.repo, "git", "push", "-q", "origin", "gone")
	run(t, h.repo, "git", "checkout", "-q", "main")
	pr, err := h.gh.CreatePR(h.ctx, "gone", "main", "Gone", "by hand")
	if err != nil {
		t.Fatal(err)
	}
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("g", "Gone")},
		Adopt: &contract.Adopt{Branch: "gone", Key: "g"}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Gone"]

	h.gh.mu.Lock()
	h.gh.findErr = "network down"
	h.gh.mu.Unlock()
	if _, err := Queue(h.ctx, h.r, id, ""); err == nil {
		t.Fatal("queue went on without the PR")
	}
	if b := h.show(id); b.Stage() != "" || !b.Has(beads.Ready) {
		t.Fatalf("a transient error wrote: %v", b.Labels)
	}

	h.gh.mu.Lock()
	h.gh.findErr = ""
	h.gh.find(strconv.Itoa(pr.Number)).state = "CLOSED"
	h.gh.mu.Unlock()
	if _, err := Queue(h.ctx, h.r, id, ""); err == nil || !strings.Contains(err.Error(), "is closed") {
		t.Errorf("queue: %v", err)
	}
	if b := h.show(id); b.Stage() != "" {
		t.Errorf("queued with a closed PR: %v", b.Labels)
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

// Queue on a below-the-bar Later bead carrying ready, refined, refine-sent,
// and an earlier approval takes requestQueue and clears those labels so the
// bead lands in Shaping and refinement can shape it again.
func TestQueueRequestQueueClearsStaleLabels(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "update.args")
	b := beads.Bead{
		ID:                 "b-1",
		Title:              "Short spec",
		Type:               "task",
		Status:             beads.StatusDeferred,
		Description:        "why",
		AcceptanceCriteria: "- [ ] ok",
		Design:             "x.go.", // missing Out of scope and size:*
		Labels:             []string{beads.SetAside, beads.Ready, pipeline.Refined, pipeline.RefineSent, beadtype.RiskLabel("security"), beadtype.ApprovedLabel("security")},
	}
	raw, err := json.Marshal([]beads.Bead{b})
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bd")
	script := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  show) cat <<'EOF'\n" + string(raw) + "\nEOF\n;;\n" +
		"  update) printf '%s\\n' \"$@\" > " + strconv.Quote(argsFile) + " ;;\n" +
		"  *) echo \"unexpected bd command: $*\" >&2; exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "demo")}
	if _, err := Queue(t.Context(), r, b.ID, ""); err != nil {
		t.Fatalf("Queue: %v", err)
	}
	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read update args: %v", err)
	}
	args := strings.Split(strings.TrimSpace(string(got)), "\n")
	after := b
	after.Labels = slices.Clone(b.Labels)
	var removed []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--status":
			i++
			after.Status = args[i]
		case "--add-label":
			i++
			if !after.Has(args[i]) {
				after.Labels = append(after.Labels, args[i])
			}
		case "--remove-label":
			i++
			removed = append(removed, args[i])
			after.Labels = slices.DeleteFunc(after.Labels, func(l string) bool { return l == args[i] })
		}
	}
	for _, want := range append([]string{beads.SetAside, beads.Ready, pipeline.Refined, pipeline.RefineSent}, beadtype.Settled()...) {
		if !slices.Contains(removed, want) {
			t.Errorf("removed = %v; missing %q", removed, want)
		}
	}
	if after.Status != beads.StatusOpen || !after.Has(pipeline.QueueRequest) ||
		after.Has(beads.SetAside) || after.Has(beads.Ready) || after.Has(pipeline.Refined) ||
		after.Has(pipeline.RefineSent) || after.Has(beadtype.ApprovedLabel("security")) {
		t.Errorf("after requestQueue: %s %v", after.Status, after.Labels)
	}
	if col := pipeline.Column(&after, pipeline.State{}, false, time.Now()); col != pipeline.ColShaping {
		t.Errorf("column = %q, want %q", col, pipeline.ColShaping)
	}
	backlog := pipeline.Backlog([]beads.Bead{after})
	if len(backlog) != 1 || backlog[0].ID != after.ID {
		t.Errorf("backlog = %+v; want %s touchable by refinement", backlog, after.ID)
	}
}

// The lead's Approve on a bead with nothing to approve says why: one
// refinement has not checked yet shows in Needs you once it has, and a
// queued one is past approving.
func TestE2EApproveNothingYet(t *testing.T) {
	h := newHarness(t, 0, true)
	risk := beadtype.RiskLabel("security")
	for _, c := range []struct {
		name           string
		remove, labels []string
		want           string
	}{
		{"ready, not refined yet", []string{beads.StageImplement}, []string{beads.Ready, risk},
			"refinement has not checked it yet; it shows in Needs you once it has"},
		{"queued", nil, []string{risk}, "it is queued already"},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := h.bead(c.name, "x.txt", "x\n")
			if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Remove: c.remove, Add: c.labels}); err != nil {
				t.Fatal(err)
			}
			msg, err := Approve(h.ctx, h.r, id, "")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Approve: %q, %v; want an error saying %q", msg, err, c.want)
			}
			if b := h.show(id); b.Has(beadtype.ApprovedLabel("security")) {
				t.Errorf("approved: %v", b.Labels)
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

// overlapChange runs call while a change holds bead id between its read and
// its write: call must wait for the change, which writes a new design and
// takes off refined and the approvals as pipeline.Change does. It returns
// call's error.
func (h *harness) overlapChange(id string, call func() error) error {
	h.t.Helper()
	unlock, err := h.r.lockBacklog(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		unlock()
		h.t.Fatalf("it did not wait for the change: %v", err)
	case <-time.After(2 * time.Second):
	}
	text := beads.Text{Title: h.show(id).Title, Description: "why it matters", Acceptance: "- [ ] it works\n", Design: "y.go. Out of scope: the rest.", Priority: 2}
	if err := h.bd.Update(h.ctx, id, "eric", beads.Update{Text: &text, Remove: []string{pipeline.Refined, beadtype.ApprovedLabel("design")}}); err != nil {
		h.t.Fatal(err)
	}
	unlock()
	return <-done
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
		_, err := queueBead(h.ctx, h.r, id, time.Now(), "shaped, with no risk: it joined the queue")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Stage() != "" || b.Has(pipeline.Refined) {
		t.Errorf("after the change: %v; want no stage and not refined", b.Labels)
	}
}

// The lead's Approve of a bead a change holds waits for the change, and then
// refuses the bead the change sent back to Shaping, though it names the same
// risk (factory-958r).
func TestE2EApproveWaitsForAChange(t *testing.T) {
	h := newHarness(t, 0, true)
	a := readyBead("a", "Approved while changed")
	a.Risks = []string{"design"}
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{a}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids[a.Title]
	h.refine(id)
	seen := pipeline.Hash(h.show(id))
	err = h.overlapChange(id, func() error {
		_, err := Approve(h.ctx, h.r, id, seen)
		return err
	})
	if !errors.Is(err, pipeline.ErrStale) {
		t.Errorf("approve of the old spec: %v, want it refused as stale", err)
	}
	if b := h.show(id); b.Has(beadtype.ApprovedLabel("design")) || !b.Has(beadtype.RiskLabel("design")) {
		t.Errorf("after the change: %v; want the risk, not approved", b.Labels)
	}
	// From the board without a view to check: it is refused as unshaped.
	if _, err := Approve(h.ctx, h.r, id, ""); err == nil || !strings.Contains(err.Error(), "refinement has not checked it") {
		t.Errorf("approve after the change: %v", err)
	}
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
