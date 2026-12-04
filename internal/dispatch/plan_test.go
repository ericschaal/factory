package dispatch

import (
	"bufio"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/runrec"
)

func readyBead(key, title string) contract.PlannedBead {
	return contract.PlannedBead{Key: key, Title: title, Type: "task", Description: "why it matters", Criteria: []string{"it works"},
		Design: "x.go. Out of scope: the rest.", Size: "s", Priority: 2, Deps: []string{}, Ready: true}
}

// applyIn checks and applies a plan as conversation conv would.
func (h *harness) applyIn(conv string, p contract.Plan) (map[string]string, error) {
	h.t.Helper()
	raw, _ := json.Marshal(p)
	p, err := CheckPlan(h.ctx, h.r, raw, conv)
	if err != nil {
		return nil, err
	}
	if _, err := ApplyPlan(h.ctx, h.r, p, "opus", "interactive", conv); err != nil {
		h.t.Fatal(err)
	}
	ids := map[string]string{}
	all, _ := h.bd.List(h.ctx, "open,deferred", "")
	for _, b := range all {
		ids[b.Title] = b.ID
	}
	return ids, nil
}

func (h *harness) gone(id string) bool {
	_, err := h.bd.Show(h.ctx, id)
	return err != nil
}

// In a factory plan conversation, what apply files ready is a draft: no
// stage, so no run picks it up, until the lead's go queues it.
func TestE2EPlanDrafts(t *testing.T) {
	h := newHarness(t, 1, true)
	old, _ := h.bd.Create(h.ctx, "eric", "Old idea", "task", "3", "rough", nil)
	queued := h.bead("Queued already", "q.txt", "q\n")

	g := readyBead("g", "Groomed idea")
	g.ID = old
	q := readyBead("q", "Queued already")
	q.ID = queued
	later := readyBead("l", "Ready later")
	later.Ready = false
	ids, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A"), g, q, later}})
	if err != nil {
		t.Fatal(err)
	}
	// Filed not ready, then groomed ready in the same conversation: still a
	// bead it filed.
	later = readyBead("l", "Ready later")
	later.ID = ids["Ready later"]
	if _, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{later}}); err != nil {
		t.Fatal(err)
	}
	if lb := h.show(later.ID); !lb.Has(beads.Draft) || !lb.Has(beads.DraftFiled) {
		t.Errorf("groomed ready: %v", lb.Labels)
	}
	a := h.show(ids["New A"])
	if a.Stage() != "" || !a.Has(beads.Draft) || a.DraftConversation() != "c1" || !a.Has(beads.DraftFiled) {
		t.Errorf("filed: %v", a.Labels)
	}
	if gb := h.show(old); gb.Stage() != "" || gb.DraftConversation() != "c1" || gb.Has(beads.DraftFiled) {
		t.Errorf("groomed: %v", gb.Labels)
	}
	if qb := h.show(queued); qb.Stage() != beads.StageImplement || qb.Has(beads.Draft) {
		t.Errorf("grooming took queued work out of the pipeline: %v", qb.Labels)
	}

	h.tick()
	if b := h.show(a.ID); b.Assignee != "" || b.Status != "open" {
		t.Errorf("a run took the draft: %+v", b)
	}

	// Another conversation can neither groom, withdraw nor settle c1's drafts.
	ga := readyBead("x", "New A")
	ga.ID = a.ID
	if _, err := h.applyIn("c2", contract.Plan{Beads: []contract.PlannedBead{ga}}); err == nil || !strings.Contains(err.Error(), "another planning conversation") {
		t.Errorf("c2 groomed c1's draft: %v", err)
	}
	if _, err := h.applyIn("c2", contract.Plan{Beads: []contract.PlannedBead{}, Withdraw: []string{a.ID}}); err == nil {
		t.Error("c2 withdrew c1's draft")
	}
	if _, err := SettleDrafts(h.ctx, h.r, "c2", false); err != nil || h.gone(a.ID) {
		t.Errorf("c2 discarded c1's draft: %v", err)
	}

	// No: the filed draft goes, the bead that existed before stays, not ready.
	if _, err := SettleDrafts(h.ctx, h.r, "c1", false); err != nil {
		t.Fatal(err)
	}
	if !h.gone(a.ID) || !h.gone(later.ID) {
		t.Error("a bead the conversation filed was not deleted")
	}
	if gb := h.show(old); gb.Has(beads.Draft) || gb.Stage() != "" || len(gb.DraftLabels()) != 0 || gb.Title != "Groomed idea" {
		t.Errorf("the existing bead: %+v", gb)
	}
	if qb := h.show(queued); qb.Stage() != beads.StageImplement {
		t.Errorf("discard touched queued work: %v", qb.Labels)
	}
}

// Go queues each draft once, at the stage it was planned for.
func TestE2EPlanGo(t *testing.T) {
	h := newHarness(t, 0, true)
	old, _ := h.bd.Create(h.ctx, "eric", "Old idea", "task", "3", "rough", nil)
	if err := h.bd.Update(h.ctx, old, "eric", beads.Update{Status: "deferred"}); err != nil {
		t.Fatal(err)
	}
	g := readyBead("g", "Groomed idea")
	g.ID = old
	idea := readyBead("i", "Rough idea")
	idea.Ready = false
	ids, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A"), g, idea}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := SettleDrafts(h.ctx, h.r, "c1", true); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{ids["New A"], old} {
			b := h.show(id)
			stages := slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return !strings.HasPrefix(l, "stage:") })
			if !slices.Equal(stages, []string{beads.StageImplement}) || len(b.DraftLabels()) != 0 || b.Status != "open" {
				t.Errorf("go #%d, %s: %s %v", i+1, id, b.Status, b.Labels)
			}
		}
	}
	if b := h.show(ids["Rough idea"]); b.Stage() != "" || len(b.DraftLabels()) != 0 {
		t.Errorf("go on a bead filed not ready: %v", b.Labels)
	}
	if n := len(h.records(old)); n != 2 {
		t.Errorf("%d records on the groomed bead, want the plan's and one queue", n)
	}
}

// The lead rejects a bead mid-conversation: the plan withdraws it.
func TestE2EPlanWithdraw(t *testing.T) {
	h := newHarness(t, 0, true)
	old, _ := h.bd.Create(h.ctx, "eric", "Old idea", "task", "3", "rough", nil)
	g := readyBead("g", "Groomed idea")
	g.ID = old
	ids, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A"), g}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{}, Withdraw: []string{old}}); err == nil || h.gone(old) {
		t.Errorf("withdrew a bead that existed before: %v", err)
	}
	if _, err := h.applyIn("", contract.Plan{Beads: []contract.PlannedBead{}, Withdraw: []string{ids["New A"]}}); err == nil || h.gone(ids["New A"]) {
		t.Errorf("withdrew outside the conversation: %v", err)
	}
	if _, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{}, Withdraw: []string{ids["New A"]}}); err != nil || !h.gone(ids["New A"]) {
		t.Errorf("withdraw: %v", err)
	}

	// An earlier apply filed beads that depend on, or sit under, the one the
	// lead rejects: withdrawing it alone would drop those links.
	epic := contract.PlannedBead{Key: "e", Title: "Epic", Type: "epic", Description: "d", Criteria: []string{"c"}, Size: "none", Priority: 2, Deps: []string{}}
	child := readyBead("c", "Child")
	child.Parent = "e"
	needs := readyBead("n", "Needs base")
	needs.Deps = []string{"b"}
	ids, err = h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{epic, child, readyBead("b", "Base"), needs}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ids["Base"], ids["Epic"]} {
		if _, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{}, Withdraw: []string{id}}); err == nil || !strings.Contains(err.Error(), "is a dep of") || h.gone(id) {
			t.Errorf("withdrew %s, which an earlier draft needs: %v", id, err)
		}
	}
	if _, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{}, Withdraw: []string{ids["Base"], ids["Needs base"]}}); err != nil {
		t.Errorf("withdraw with its dependent: %v", err)
	}
}

// When the conversation ends, the lead sees its drafts and answers once; no
// answer leaves them for the next factory plan, which asks again.
func TestE2EAskGo(t *testing.T) {
	h := newHarness(t, 0, true)
	dir := t.TempDir()
	ids, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A")}})
	if err != nil {
		t.Fatal(err)
	}
	a := ids["New A"]
	live, err := LockConversation(dir, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := Leftover(h.ctx, h.r, dir); len(left) != 0 {
		t.Errorf("a live conversation's drafts are leftovers: %v", left)
	}
	var out strings.Builder
	if err := AskGo(h.ctx, h.r, "c1", bufio.NewReader(strings.NewReader("")), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), a) || !strings.Contains(out.String(), "New A") || !h.show(a).Has(beads.Draft) {
		t.Errorf("no answer:\n%s", out.String())
	}
	live.Close() // the terminal was killed

	left, _ := Leftover(h.ctx, h.r, dir)
	if !slices.Equal(left, []string{"c1"}) {
		t.Fatalf("leftovers %v", left)
	}
	out.Reset()
	if err := AskGo(h.ctx, h.r, "c1", bufio.NewReader(strings.NewReader("go\n")), &out); err != nil {
		t.Fatal(err)
	}
	if b := h.show(a); b.Stage() != beads.StageImplement || b.Has(beads.Draft) {
		t.Errorf("go: %v\n%s", b.Labels, out.String())
	}

	ids, _ = h.applyIn("c3", contract.Plan{Beads: []contract.PlannedBead{readyBead("b", "New B")}})
	out.Reset()
	if err := AskGo(h.ctx, h.r, "c3", bufio.NewReader(strings.NewReader("not yet\n")), &out); err != nil {
		t.Fatal(err)
	}
	if !h.gone(ids["New B"]) {
		t.Errorf("anything but go discards:\n%s", out.String())
	}
}

// A headless plan's drafts are under its run id, with no lock in the plans
// dir: while it runs they are its own, and once it ended factory plan offers
// them, saying the Telegram buttons settle them too.
func TestE2EAskGoHeadless(t *testing.T) {
	h := newHarness(t, 0, true)
	dir := t.TempDir()
	run := runrec.RunPrefix + "plan-1"
	_ = h.r.Log.Add(events.Event{Run: run, Event: events.PlanStarted, Detail: "add CSV export"})
	ids, err := h.applyIn(run, contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "New A")}})
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := Leftover(h.ctx, h.r, dir); len(left) != 0 {
		t.Errorf("a running headless plan's drafts are leftovers: %v", left)
	}

	_ = h.r.Log.Add(events.Event{Run: run, Event: events.PlanEnded, Detail: "id title"})
	left, _ := Leftover(h.ctx, h.r, dir)
	if !slices.Equal(left, []string{run}) {
		t.Fatalf("leftovers %v", left)
	}
	var out strings.Builder
	if err := AskGo(h.ctx, h.r, run, bufio.NewReader(strings.NewReader("")), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Telegram plan \"add CSV export\"", "Go and Discard buttons on Telegram settle them as well", ids["New A"]} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}

// A plan that adopts a branch in a conversation opens no PR before the
// lead's go: a discarded plan leaves GitHub untouched, and go adopts the
// branch as it queues the draft.
func TestE2EPlanAdoptDraft(t *testing.T) {
	h := newHarness(t, 0, true)
	for _, branch := range []string{"no-thanks", "outside"} {
		run(t, h.repo, "git", "checkout", "-q", "-b", branch)
		writeFile(t, filepath.Join(h.repo, branch+".txt"), "o\n")
		run(t, h.repo, "git", "add", branch+".txt")
		run(t, h.repo, "git", "commit", "-qm", "feat: "+branch)
		run(t, h.repo, "git", "push", "-q", "origin", branch)
		run(t, h.repo, "git", "checkout", "-q", "main")
	}
	noPR := func(branch string) bool {
		t.Helper()
		pr, err := h.gh.FindPR(h.ctx, branch)
		if err != nil {
			t.Fatal(err)
		}
		return pr == nil
	}

	ids, err := h.applyIn("c1", contract.Plan{Beads: []contract.PlannedBead{readyBead("n", "Not this")},
		Adopt: &contract.Adopt{Branch: "no-thanks", Key: "n"}})
	if err != nil {
		t.Fatal(err)
	}
	n := h.show(ids["Not this"])
	if n.Stage() != "" || n.DraftStage() != beads.StageCI || n.DraftBranch() != "no-thanks" || !noPR("no-thanks") {
		t.Errorf("adopted before go: %v", n.Labels)
	}
	if _, err := SettleDrafts(h.ctx, h.r, "c1", false); err != nil {
		t.Fatal(err)
	}
	if !h.gone(n.ID) || !noPR("no-thanks") {
		t.Error("discard left the bead or a PR")
	}

	ids, err = h.applyIn("c2", contract.Plan{Beads: []contract.PlannedBead{readyBead("o", "Adopt it")},
		Adopt: &contract.Adopt{Branch: "outside", Key: "o"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SettleDrafts(h.ctx, h.r, "c2", true); err != nil {
		t.Fatal(err)
	}
	o := h.show(ids["Adopt it"])
	pr, _ := h.gh.FindPR(h.ctx, "outside")
	if o.Stage() != beads.StageCI || len(o.DraftLabels()) != 0 || pr == nil || !strings.Contains(pr.Body, "Bead: "+o.ID) {
		t.Fatalf("go: %v, PR %+v", o.Labels, pr)
	}
	if c := count(h.records(o.ID), func(r runrec.Doc) bool { return r.Mode == "adopt" && r.PR == pr.URL && r.Head == pr.HeadRefOid }); c != 1 {
		t.Errorf("%d adopt records with the PR, want 1", c)
	}
}

// Go on a draft whose branch's PR was closed meanwhile keeps the bead not
// ready, as a later go would fail the same way; a transient error leaves the
// draft for a later go to retry.
func TestE2EPlanAdoptDraftPRClosed(t *testing.T) {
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
	ids, err := h.applyIn("c", contract.Plan{Beads: []contract.PlannedBead{readyBead("g", "Gone")},
		Adopt: &contract.Adopt{Branch: "gone", Key: "g"}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Gone"]

	h.gh.mu.Lock()
	h.gh.findErr = "network down"
	h.gh.mu.Unlock()
	out, err := SettleDrafts(h.ctx, h.r, "c", true)
	if err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); !strings.Contains(out, "could not adopt gone, left a draft") || b.DraftBranch() != "gone" || b.Stage() != "" {
		t.Fatalf("a transient error: %q, labels %v", out, b.Labels)
	}

	h.gh.mu.Lock()
	h.gh.findErr = ""
	h.gh.find(strconv.Itoa(pr.Number)).state = "CLOSED"
	h.gh.mu.Unlock()
	out, err = SettleDrafts(h.ctx, h.r, "c", true)
	if err != nil {
		t.Fatal(err)
	}
	if want := id + " kept, not ready: gone's PR is closed or merged"; !strings.Contains(out, want) {
		t.Errorf("go said %q, want %q", out, want)
	}
	b := h.show(id)
	if len(b.DraftLabels()) != 0 || b.Stage() != "" || b.Status == "closed" {
		t.Fatalf("after go: status %s, labels %v", b.Status, b.Labels)
	}
	if c := count(h.records(id), func(r runrec.Doc) bool {
		return r.Mode == "keep" && strings.Contains(r.Handoff, "gone") && strings.Contains(r.Handoff, "closed")
	}); c != 1 {
		t.Errorf("%d keep records naming the branch, want 1", c)
	}

	if out, err := SettleDrafts(h.ctx, h.r, "c", true); err != nil || out != "" {
		t.Errorf("a second go: %q, %v", out, err)
	}
	if after := h.show(id); !slices.Equal(after.Labels, b.Labels) || after.Status != b.Status {
		t.Errorf("a second go changed the bead: %v → %v", b.Labels, after.Labels)
	}
}
