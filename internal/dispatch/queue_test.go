package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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

// The lead's Not now and Send to planner on a bead a change holds wait for
// the change, and then refuse the bead the change rewrote (factory-duck).
func TestE2ELaterAndReplanWaitForAChange(t *testing.T) {
	for _, tt := range []struct {
		name string
		act  func(ctx context.Context, r *Repo, id, seen string) (string, error)
	}{
		{"later", Later},
		{"send to planner", func(ctx context.Context, r *Repo, id, seen string) (string, error) {
			return RequestReplan(ctx, r, id, seen, nil, "")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 0, true)
			ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "Moved while changed")}})
			if err != nil {
				t.Fatal(err)
			}
			id := ids["Moved while changed"]
			before := h.show(id)
			err = h.overlapChange(id, func() error {
				_, err := tt.act(h.ctx, h.r, id, pipeline.Hash(before))
				return err
			})
			if !errors.Is(err, pipeline.ErrStale) {
				t.Errorf("action on the old spec: %v, want it refused as stale", err)
			}
			if b := h.show(id); b.Status != before.Status || b.Has(beads.Replan) || b.Design != "y.go. Out of scope: the rest." {
				t.Errorf("after the change: status %s, labels %v, design %q; want the change's bead, not moved", b.Status, b.Labels, b.Design)
			}
		})
	}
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
		_, err := h.d.queueBead(h.ctx, h.r, id, time.Now(), "shaped, with no risk: it joined the queue")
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

// A queue record comment that fails to save after giveStage commits is warned
// about, while keeping the queued stage and success response on both manual
// and automatic queueing paths.
func TestQueueRecordCommentFailureIsLogged(t *testing.T) {
	const id = "sample-a"
	for _, tt := range []struct {
		name string
		act  func(ctx context.Context, r *Repo, id string) (string, error)
	}{
		{"manual", func(ctx context.Context, r *Repo, id string) (string, error) {
			return Queue(ctx, r, id, "")
		}},
		{"automatic", func(ctx context.Context, r *Repo, id string) (string, error) {
			d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
			return d.queueBead(ctx, r, id, time.Now(), "shaped, with no risk: it joined the queue")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logged strings.Builder
			previous := log.Writer()
			log.SetOutput(&logged) // where the default slog logger writes
			t.Cleanup(func() { log.SetOutput(previous) })

			b := beads.Bead{
				ID:                 id,
				Title:              "Export run history",
				Type:               "task",
				Status:             beads.StatusOpen,
				Revision:           "1",
				Description:        "Export run history as JSON.",
				AcceptanceCriteria: "- [ ] exports run history",
				Design:             "queue.go. Out of scope: imports.",
				Labels:             []string{beads.Ready, pipeline.Refined, "size:s"},
			}
			store := newMemBeadStore(b)
			r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)
			r.BD = refusingComments{store}

			out, err := tt.act(t.Context(), r, id)
			wantOut := id + " queued: " + b.Title + ", at " + beads.StageImplement + "."
			if err != nil || out != wantOut {
				t.Fatalf("queue = %q, %v; want %q, nil", out, err, wantOut)
			}
			after, err := store.Show(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if after.Stage() != beads.StageImplement || after.Status != beads.StatusOpen || after.Has(beads.Ready) {
				t.Errorf("bead after queue: status %s, labels %v; want open at %s without ready", after.Status, after.Labels, beads.StageImplement)
			}
			got := logged.String()
			if n := strings.Count(got, "\n"); n != 1 {
				t.Errorf("logged %d lines, want 1:\n%s", n, got)
			}
			for _, want := range []string{"WARN", "write queue record comment", "repo=sample", "bead=" + id, `error="comment refused"`} {
				if !strings.Contains(got, want) {
					t.Errorf("warning lacks %q:\n%s", want, got)
				}
			}
		})
	}
}

// A lead's action refused on a view of the bead that is no longer current, or
// on a bead that cannot be read, leaves the Backlog lock free for the next
// action, and says what did not happen in its own words.
func TestE2ERefusedLeadActionReleasesTheLock(t *testing.T) {
	h := newHarness(t, 0, true)
	ids, err := h.apply(contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "Refused")}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["Refused"]
	h.refine(id)
	before := h.show(id)
	replan := func(ctx context.Context, r *Repo, id, seen string) (string, error) {
		return RequestReplan(ctx, r, id, seen, nil, "")
	}
	for _, tt := range []struct {
		name  string
		act   func(ctx context.Context, r *Repo, id, seen string) (string, error)
		stale string
	}{
		{"queue", Queue, "nothing was written, look again"},
		{"approve", Approve, "nothing was written, look again"},
		{"later", Later, "nothing was done, look again"},
		{"send to planner", replan, "nothing was sent, look again"},
	} {
		lockIsFree := func(t *testing.T) {
			t.Helper()
			ctx, cancel := context.WithTimeout(h.ctx, 2*time.Second)
			defer cancel()
			unlock, err := h.r.lockBacklog(ctx)
			if err != nil {
				t.Fatalf("the lock after the refusal: %v, want it free", err)
			}
			unlock()
		}
		t.Run(tt.name+"/stale view", func(t *testing.T) {
			_, err := tt.act(h.ctx, h.r, id, "stale")
			if want := id + ": " + pipeline.ErrStale.Error() + "; " + tt.stale; !errors.Is(err, pipeline.ErrStale) || err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
			lockIsFree(t)
		})
		t.Run(tt.name+"/unreadable bead", func(t *testing.T) {
			if _, err := tt.act(h.ctx, h.r, "t-missing", "stale"); err == nil || errors.Is(err, pipeline.ErrStale) {
				t.Errorf("err = %v, want the read's error", err)
			}
			lockIsFree(t)
		})
	}
	if _, err := replan(h.ctx, h.r, id, ""); !errors.Is(err, pipeline.ErrStale) {
		t.Errorf("send to planner with no view: %v, want it refused as stale", err)
	}
	if after := h.show(id); pipeline.Hash(after) != pipeline.Hash(before) {
		t.Errorf("a refused action changed the bead: %v", after.Labels)
	}
}
