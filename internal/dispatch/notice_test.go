package dispatch

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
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
	ds := []pipeline.RepoDigest{
		{Repo: "prysm", Digest: prysm},
		{Repo: "factory", Digest: pipeline.Digest{Closed: 12}},
		{Repo: "broken", Digest: pipeline.Digest{Closed: 2, Spend: pipeline.Spend{USD: 1.5}, BeadsErr: "bd: exit 1"}},
	}
	got := digestNotice(ds, now).Message().Text
	want := "<b>📋 Digest</b>\nprysm: 3 closed, 1 waiting on you, 1 stuck\nfactory: 12 closed\nbroken: 2 closed, $1.50 in tokens, could not read beads\nWaiting on you 2d 2h: Add CSV export (p-1)\nStuck 30h: Fix login (p-2)"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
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
	qid := rec.Question.ID
	summary := []notify.Option{
		{Label: "OK", Data: answerData("t", id, qid, "ok")},
		{Label: "Stop", Data: answerData("t", id, qid, "stop")},
		{Label: "Tell me more", Data: answerData("t", id, qid, "more")},
	}
	if got := h.n.sent[0].Options; !slices.Equal(got, summary) {
		t.Fatalf("summary buttons %+v, want %+v", got, summary)
	}
	h.tap(h.n.sent[0], "Tell me more")
	m := h.n.sent[1]
	want = "<b>❓ Your call</b> Asks\nKeep the v1 endpoint?\nA) Keep it: old clients keep working\nB) Remove it: a smaller API\nRecommended: A, because old clients use it.\n<i>[t] " + id + "</i>"
	if m.Text != want {
		t.Errorf("got\n%s\nwant\n%s", m.Text, want)
	}
	full := []notify.Option{
		{Label: "A", Data: answerData("t", id, qid, "A")},
		{Label: "B", Data: answerData("t", id, qid, "B")},
		{Label: "Stop", Data: answerData("t", id, qid, "stop")},
	}
	if !slices.Equal(m.Options, full) {
		t.Errorf("full question buttons %+v, want %+v", m.Options, full)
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

// noticeNewBeads logs bead.filed once per bead created after the log began,
// never again when its labels change, and skips beads already carrying
// drop-requested.
func TestNoticeNewBeadsLogsOnceAcrossLabelChanges(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	log := events.Open(dir, "demo")
	log.First = now.Add(-time.Hour)
	r := testRepo(&Repo{Name: "demo", Path: dir, Log: log}, &config.Repo{})
	d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})

	// First tick: t-1 is new; t-2 already has drop-requested before it was ever noticed.
	d.noticeNewBeads(r, []beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageImplement}},
		{ID: "t-2", Title: "Dropped early", Status: "open", CreatedAt: now, Labels: []string{beads.StageImplement, beads.DropRequested}},
	})

	// Second tick: t-1's labels change to stage:ci and then gain drop-requested.
	d.noticeNewBeads(r, []beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageCI}},
	})
	d.noticeNewBeads(r, []beads.Bead{
		{ID: "t-1", Title: "One", Status: "open", CreatedAt: now, Labels: []string{beads.StageCI, beads.DropRequested}},
	})

	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Bead != "t-1" || evs[0].Event != events.BeadFiled || evs[0].Detail != beads.StageImplement {
		t.Fatalf("events = %+v, want only one bead.filed for t-1 with %s", evs, beads.StageImplement)
	}
}

func TestNoticeOnce(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Name: "demo", Path: dir, Log: events.Open(dir, "demo")}
	n := &fakeNotifier{}
	d := New(&config.Global{}, []*Repo{r}, nil, n, nil)
	ev := events.Event{Bead: "t-1", Title: "Task", Event: events.ReadyToMerge, Detail: "sha1"}
	notice := notify.Notice{Kind: notify.ReadyToMerge, Repo: r.Name, Bead: "t-1", Title: "Task", Line: "Ready."}

	d.noticeOnce(context.Background(), r, ev, notice)
	d.noticeOnce(context.Background(), r, ev, notice)
	if got := len(n.messages()); got != 1 {
		t.Fatalf("sent %d messages for duplicate event, want 1", got)
	}
	if got, want := n.messages()[0].Text, notice.Message().Text; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}

	ev.Detail = "sha2"
	d.noticeOnce(context.Background(), r, ev, notice)
	if got := len(n.messages()); got != 2 {
		t.Fatalf("sent %d messages after new detail, want 2", got)
	}
	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("logged %d events, want 2: %+v", len(evs), evs)
	}
}
