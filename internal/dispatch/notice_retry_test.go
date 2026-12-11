package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

type retryNotifier struct {
	fakeNotifier
	err error
}

func (n *retryNotifier) Send(ctx context.Context, m notify.Message) error {
	if n.err != nil {
		return n.err
	}
	return n.fakeNotifier.Send(ctx, m)
}

func TestPendingNoticeSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	ev := events.Event{Bead: "t-1", Event: events.ReadyToMerge, Detail: "head"}
	notice := notify.Notice{Kind: notify.ReadyToMerge, Repo: "demo", Bead: ev.Bead, Line: "Ready."}

	for _, tc := range []struct {
		name      string
		interrupt func(*testing.T, *Repo, *Dispatcher)
	}{
		{"send failure", func(t *testing.T, r *Repo, d *Dispatcher) {
			t.Helper()
			d.noticeOnce(ctx, r, ev, notice)
			if !r.Log.Seen(ev.Bead, ev.Event, ev.Detail) {
				t.Fatal("event was not recorded before send")
			}
		}},
		{"before event recorded", func(t *testing.T, r *Repo, _ *Dispatcher) {
			t.Helper()
			if err := saveNotice(noticePath(r, ev), pendingNotice{Event: ev, Message: notice.Message()}); err != nil {
				t.Fatal(err)
			}
		}},
		{"event log unavailable", func(t *testing.T, r *Repo, d *Dispatcher) {
			t.Helper()
			path := events.Path(r.Path)
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			d.noticeOnce(ctx, r, ev, notice)
			if r.Log.Seen(ev.Bead, ev.Event, ev.Detail) {
				t.Fatal("event is marked recorded after a write failure")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repoPath := t.TempDir()
			repo := &Repo{Name: "demo", Path: repoPath, Log: events.Open(repoPath, "demo")}
			channel := &retryNotifier{err: errors.New("Telegram unavailable")}
			d := New(&config.Global{}, []*Repo{repo}, nil, channel, nil)
			tc.interrupt(t, repo, d)
			if got := channel.messages(); len(got) != 0 {
				t.Fatalf("sent before recovery: %+v", got)
			}
			if _, err := os.Stat(noticePath(repo, ev)); err != nil {
				t.Fatalf("pending notice: %v", err)
			}

			repo.Log = events.Open(repoPath, "demo")
			channel.err = nil
			d = New(&config.Global{}, []*Repo{repo}, nil, channel, nil)
			d.retryNotices(ctx)
			d.noticeOnce(ctx, repo, ev, notice)
			d.retryNotices(ctx)
			got := channel.messages()
			if len(got) != 1 || got[0].Text != notice.Message().Text {
				t.Fatalf("sent after restart: %+v", got)
			}
			if _, err := os.Stat(noticePath(repo, ev)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("acknowledged notice still pending: %v", err)
			}
			evs, err := events.Read(events.Path(repoPath))
			if err != nil || len(evs) != 1 || evs[0].Detail != ev.Detail {
				t.Fatalf("event history: %+v, %v", evs, err)
			}
		})
	}
}

type noticeQuestionStore struct {
	beadStore
	bead *beads.Bead
	err  error
}

func (s *noticeQuestionStore) Show(context.Context, string) (*beads.Bead, error) {
	return s.bead, s.err
}

func setNoticeQuestionState(t *testing.T, b *beads.Bead, s pipeline.State) {
	t.Helper()
	s.V = pipeline.StateVersion
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	b.Metadata = map[string]json.RawMessage{beadtype.MetaKey: raw}
}

func TestPendingEscalationAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name           string
		logUnavailable bool
		advance        func(*beads.Bead, *pipeline.State)
		want           int
	}{
		{name: "still waiting", want: 1},
		{name: "answered", advance: func(b *beads.Bead, _ *pipeline.State) { b.Status = beads.StatusOpen }},
		{name: "answered before event could be recorded", logUnavailable: true, advance: func(b *beads.Bead, _ *pipeline.State) { b.Status = beads.StatusOpen }},
		{name: "lead action noted", advance: func(_ *beads.Bead, s *pipeline.State) { s.AnsweredQuestion = s.QuestionID() }},
		{name: "stage advanced", advance: func(b *beads.Bead, _ *pipeline.State) { b.Labels[0] = beads.StageReview }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			q := &contract.Question{ID: "1", Proposal: "I'll keep the old endpoint."}
			b := &beads.Bead{ID: "t-1", Title: "Task", Status: beads.StatusBlocked, Labels: []string{beads.StageImplement, beads.NeedsHuman}}
			state := pipeline.State{Question: q}
			setNoticeQuestionState(t, b, state)
			store := &noticeQuestionStore{bead: b}
			r := &Repo{Name: "demo", Path: dir, BD: store, Log: events.Open(dir, "demo")}
			channel := &retryNotifier{err: errors.New("Telegram unavailable")}
			d := New(&config.Global{}, []*Repo{r}, nil, channel, nil)
			if tc.logUnavailable {
				if err := os.MkdirAll(events.Path(dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			d.escalated(ctx, r, b, notify.Decision, q, "")
			if tc.logUnavailable {
				if err := os.Remove(events.Path(dir)); err != nil {
					t.Fatal(err)
				}
			}
			if got := len(channel.messages()); got != 0 {
				t.Fatalf("sent during outage: %d", got)
			}

			r.Log = events.Open(dir, "demo")
			channel.err = nil
			d = New(&config.Global{}, []*Repo{r}, nil, channel, nil)
			store.err = errors.New("Beads unavailable")
			d.retryNotices(ctx)
			pending, err := os.ReadDir(noticeDir(r))
			if err != nil || len(pending) != 1 || len(channel.messages()) != 0 {
				t.Fatalf("transient read should keep the notice pending, got %v, %v", pending, err)
			}
			store.err = nil
			if tc.advance != nil {
				tc.advance(b, &state)
				setNoticeQuestionState(t, b, state)
			}
			d.retryNotices(ctx)
			d.retryNotices(ctx)
			if got := len(channel.messages()); got != tc.want {
				t.Errorf("sent after restart = %d, want %d", got, tc.want)
			}
			pending, err = os.ReadDir(noticeDir(r))
			if err != nil || len(pending) != 0 {
				t.Errorf("notice still pending: %v, %v", pending, err)
			}
			evs, err := events.Read(events.Path(dir))
			if err != nil || len(evs) != 1 || evs[0].Detail != "I'll keep the old endpoint. OK?" {
				t.Errorf("escalation history = %+v, %v", evs, err)
			}
		})
	}
}

func TestMatchingEscalationTextKeepsBothEvents(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Name: "demo", Path: dir, Log: events.Open(dir, "demo")}
	channel := &fakeNotifier{}
	d := New(&config.Global{}, []*Repo{r}, nil, channel, nil)
	b := &beads.Bead{ID: "t-1", Status: beads.StatusBlocked}
	for _, id := range []string{"1", "2"} {
		q := &contract.Question{ID: id, Proposal: "I'll keep the old endpoint."}
		d.escalated(t.Context(), r, b, notify.Decision, q, "")
	}
	evs, err := events.Read(events.Path(dir))
	if err != nil || len(evs) != 2 || evs[0].NoticeID == evs[1].NoticeID || evs[0].Detail != evs[1].Detail {
		t.Fatalf("same-worded escalation history = %+v, %v", evs, err)
	}
	reopened := events.Open(dir, "demo")
	if !reopened.Seen(b.ID, events.Escalated, evs[0].Detail) {
		t.Fatal("event lookup by detail lost distinct escalation notices")
	}
	if added, err := reopened.Once(evs[0]); added || err != nil {
		t.Fatalf("recorded an existing escalation again, added = %v, error = %v", added, err)
	}
	if got := len(channel.messages()); got != 2 {
		t.Errorf("sent %d distinct escalations, want two", got)
	}
}
