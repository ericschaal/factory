package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestDigestNotice(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	prysm := pipeline.Digest{Closed: 3,
		Waiting: []pipeline.Waiting{{ID: "p-1", Title: "Add CSV export", Since: now.Add(-50 * time.Hour)}},
		Stuck:   []pipeline.StuckBead{{ID: "p-2", Title: "Fix login", Since: now.Add(-30 * time.Hour)}}}
	ds := []repoDigest{
		{"prysm", prysm},
		{"factory", pipeline.Digest{Closed: 12}},
		{"broken", pipeline.Digest{Closed: 2, Spend: pipeline.Spend{USD: 1.5}, BeadsErr: "bd: exit 1"}},
	}
	got := digestNotice(ds, now).Message().Text
	want := "<b>📋 Digest</b>\nprysm: 3 closed, 1 waiting on you, 1 stuck\nfactory: 12 closed\nbroken: 2 closed, $1.50 in tokens, could not read beads\nWaiting on you 2d 2h: Add CSV export (p-1)\nStuck 30h: Fix login (p-2)"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	for i := 0; i < 6; i++ {
		prysm.Waiting = append(prysm.Waiting, prysm.Waiting[0])
	}
	if got := digestNotice([]repoDigest{{"prysm", prysm}}, now).Message().Text; !strings.HasSuffix(got, "\nand 5 more") || strings.Count(got, "\n") != 5 {
		t.Errorf("a long digest is not cut to three beads:\n%s", got)
	}
}

// An escalation shows only the proposal; Tell me more shows the ask, each
// option, the pick, and a button per letter and Stop.
func TestEscalatedShowsQuestion(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Asks", "a.txt", "a\n")
	q := &contract.Question{Proposal: "I'll keep the old endpoint so that old clients keep working.", Ask: "Keep the v1 endpoint?",
		Options: []contract.Option{{Choice: "Keep it", Consequence: "old clients keep working"}, {Choice: "Remove it", Consequence: "a smaller API"}},
		Pick:    "A", Why: "old clients use it."}
	rec := runrec.Write{Run: "r1", Mode: "new", Outcome: beads.NeedsHuman, Started: time.Now(), Ended: time.Now(), Question: q}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	h.d.escalated(h.ctx, h.r, h.show(id), notify.Decision, rec.Question, "https://github.com/o/r/pull/7")
	want := "<b>❓ Your call</b> <a href=\"https://github.com/o/r/pull/7\">Asks</a>\nI&#39;ll keep the old endpoint so that old clients keep working. OK?\n<i>[t] " + id + "</i>"
	if got := h.n.sent[0].Text; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	h.d.HandleReply(h.ctx, notify.Reply{Data: answerData("t", id, rec.Question.ID, "more")})
	m := h.n.sent[1]
	want = "<b>❓ Your call</b> Asks\nKeep the v1 endpoint?\nA) Keep it: old clients keep working\nB) Remove it: a smaller API\nRecommended: A, because old clients use it.\n<i>[t] " + id + "</i>"
	if m.Text != want {
		t.Errorf("got\n%s\nwant\n%s", m.Text, want)
	}
	var labels []string
	for _, o := range m.Options {
		labels = append(labels, o.Label)
	}
	if strings.Join(labels, ",") != "A,B,Stop" {
		t.Errorf("buttons %v", labels)
	}
}

func TestEscalatedReportsJournalFailureAndStillNotifies(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Name: "demo", Path: dir, Log: events.Open(dir, "demo")}
	b := &beads.Bead{ID: "demo-1", Title: "Choose an endpoint"}
	q := &contract.Question{Proposal: "We can keep the old endpoint."}
	const pr = "https://github.com/o/r/pull/7"
	var out strings.Builder
	n := &fakeNotifier{}
	d := &Dispatcher{Notifier: n, Out: &out}

	d.escalated(t.Context(), r, b, notify.Decision, q, pr)
	if out.Len() != 0 {
		t.Errorf("successful escalation logged %q", out.String())
	}
	path := events.Path(dir)
	got, err := events.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Bead != b.ID || got[0].Title != b.Title || got[0].Event != events.Escalated ||
		got[0].Detail != q.Line() || got[0].Link != pr {
		t.Fatalf("unexpected escalation events: %+v", got)
	}

	t.Cleanup(blockJournal(t, r))
	d.escalated(t.Context(), r, b, notify.Decision, q, pr)
	if want := "demo demo-1: record " + events.Escalated + ": open " + path; !strings.Contains(out.String(), want) {
		t.Errorf("log = %q, want %q", out.String(), want)
	}
	if msgs := n.messages(); len(msgs) != 2 || !strings.Contains(msgs[1].Text, q.Line()) {
		t.Errorf("expected escalation notice despite journal failure, got %+v", msgs)
	}
}
