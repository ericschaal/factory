package dispatch

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/pipeline"
)

// blockJournal puts a directory where r's event log is, so reading it
// fails, and returns the func that puts the log back.
func blockJournal(t *testing.T, r *Repo) (restore func()) {
	t.Helper()
	path := events.Path(r.Path)
	aside := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.Rename(path, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aside, path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefineWaitsForAReadableJournalToEndALostRound(t *testing.T) {
	r := NewRepo(t.TempDir(), &config.Repo{})
	var out bytes.Buffer
	d := New(&config.Global{}, []*Repo{r}, nil, nil, &out)
	now := time.Now()
	d.SetNow(func() time.Time { return now })
	const run = "factory-refine-leftover"
	if err := r.Log.Add(events.Event{Event: events.RefineStarted, Run: run, Time: now.Add(-2 * d.Timeout)}); err != nil {
		t.Fatal(err)
	}
	restore := blockJournal(t, r)

	for _, ctrl := range []*config.Control{{}, {Refine: []string{controlKey(r)}}} {
		out.Reset()
		if due := d.refineDue(t.Context(), r, ctrl, true); due != nil {
			t.Errorf("refineDue with requests %v = %+v, want no round while the journal is unreadable", ctrl.Refine, due)
		}
		if !strings.Contains(out.String(), "refinement waits: read the event log") {
			t.Errorf("refineDue with requests %v logged %q, want the read failure", ctrl.Refine, out.String())
		}
	}
	if last, err := d.lastRefine(r); err == nil {
		t.Fatalf("lastRefine = %+v with an unreadable journal, want an error", last)
	}

	restore()
	d.refineDue(t.Context(), r, &config.Control{}, false)
	last, err := d.lastRefine(r)
	if err != nil {
		t.Fatal(err)
	}
	if last.Run != run || last.Fingerprint != pipeline.LostRound || last.Fails != 1 {
		t.Errorf("lastRefine = %+v, want round %s ended as lost with one failure", last, run)
	}
}

type emptyRefineStore struct{ beadStore }

func (emptyRefineStore) ListFull(context.Context, string, string) ([]beads.Bead, error) {
	return nil, nil
}

func (emptyRefineStore) KVGet(context.Context, string) (string, bool, error) {
	return "", false, nil
}

func TestRefineWaitsForAWritableJournalToEndALostRound(t *testing.T) {
	r := NewRepo(t.TempDir(), &config.Repo{})
	r.BD = emptyRefineStore{}
	var out bytes.Buffer
	d := New(&config.Global{Cap: 1, RepoCap: 1}, []*Repo{r}, nil, nil, &out)
	now := time.Now()
	d.SetNow(func() time.Time { return now })
	ctrl := &config.Control{Refine: []string{controlKey(r)}}
	const run = "factory-refine-leftover"
	started := now.Add(-2 * d.Timeout)
	if err := r.Log.Add(events.Event{Event: events.RefineStarted, Run: run, Time: started}); err != nil {
		t.Fatal(err)
	}
	lock := events.Path(r.Path) + ".lock"
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}

	if due := d.refineDue(t.Context(), r, ctrl, true); due != nil {
		t.Error("requested round was due before the lost round was recorded")
	}
	if !strings.Contains(out.String(), "record "+events.RefineEnded) {
		t.Errorf("logged %q, want the failed append", out.String())
	}
	last, err := d.lastRefine(r)
	if err != nil {
		t.Fatal(err)
	}
	if last.Run != run || !last.Started.Equal(started) || !last.Ended.IsZero() {
		t.Fatalf("lastRefine = %+v, want round %s still open", last, run)
	}

	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if due := d.refineDue(t.Context(), r, ctrl, true); due == nil || !due.forced {
		t.Error("requested round was not due after restoring writes")
	}
	last, err = readLastRefine(r)
	if err != nil {
		t.Fatal(err)
	}
	if last.Run != run || !last.Ended.Equal(now) || last.Fingerprint != pipeline.LostRound || last.Fails != 1 {
		t.Errorf("journal = %+v, want round %s ended as lost with one failure", last, run)
	}
}

func TestNoteRefineLeavesUnreadHistoryToTheJournal(t *testing.T) {
	r := NewRepo(t.TempDir(), &config.Repo{})
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	now := time.Now()
	const run = "factory-refine-earlier"
	if err := r.Log.Add(events.Event{Event: events.RefineStarted, Run: run, Time: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}

	if !d.noteRefine(r, events.Event{Event: events.RefineEnded, Run: run, Detail: pipeline.NotApplied, Time: now}) {
		t.Fatal("noteRefine did not record the event")
	}
	if l, ok := d.refineLast[r.Name]; ok {
		t.Fatalf("noteRefine seeded the history with %+v before the journal was read", l)
	}
	last, err := d.lastRefine(r)
	if err != nil {
		t.Fatal(err)
	}
	if last.Run != run || !last.Ended.Equal(now) || last.Fails != 1 {
		t.Errorf("lastRefine = %+v, want round %s started and ended with one failure", last, run)
	}
}

func TestRefineKeepsLostRoundUntilTeardownIsConfirmed(t *testing.T) {
	r := NewRepo(t.TempDir(), &config.Repo{})
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	now := time.Now()
	d.SetNow(func() time.Time { return now })
	const run = "factory-refine-leftover"
	if err := r.Log.Add(events.Event{Event: events.RefineStarted, Run: run, Time: now.Add(-2 * d.Timeout)}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pidPath(r, run), 0o700); err != nil {
		t.Fatal(err)
	}

	if next := d.refineDue(t.Context(), r, &config.Control{}, false); next != nil {
		t.Fatal("scheduled a new refinement while teardown was uncertain")
	}
	if last, err := d.lastRefine(r); err != nil || last.Run != run || !last.Ended.IsZero() {
		t.Fatalf("recorded the previous refinement as ended: %+v, %v", last, err)
	}

	if err := os.Remove(pidPath(r, run)); err != nil {
		t.Fatal(err)
	}
	d.refineDue(t.Context(), r, &config.Control{}, false)
	if last, err := d.lastRefine(r); err != nil || last.Ended.IsZero() {
		t.Fatalf("did not end the lost round after confirming teardown: %+v, %v", last, err)
	}
}

// A refinement event waiting for the journal's file lock leaves the run
// registry free, so runs in every repo stay supervised meanwhile.
func TestNoteRefineWaitingForTheJournalLeavesRunsReadable(t *testing.T) {
	r := NewRepo(t.TempDir(), &config.Repo{})
	d := New(&config.Global{}, []*Repo{r}, nil, nil, nil)
	lock, err := filelock.Lock(events.Path(r.Path) + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	noted := make(chan bool, 1)
	go func() { noted <- d.noteRefine(r, events.Event{Event: events.RefineWaited}) }()
	for d.refineMu.TryLock() { // until noteRefine holds it, on its way to the journal
		d.refineMu.Unlock()
		time.Sleep(time.Millisecond)
	}

	listed := make(chan struct{})
	go func() { d.liveRuns(); close(listed) }()
	select {
	case <-listed:
	case <-time.After(5 * time.Second):
		t.Error("liveRuns waits for a refinement event that waits for the journal")
	}
	select {
	case ok := <-noted:
		t.Fatalf("noteRefine = %t while the journal was locked, want it to wait", ok)
	default:
	}

	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if !<-noted {
		t.Error("noteRefine did not record the event once the journal was free")
	}
}

// refineDue and maybeRefine both hand planningCount and hasFreeSlot to
// RefineNow.Possible; a build's TurnBuild still records RefineWaited before
// maybeRefine's second check.
func TestRefineWaitsForPlanningAndFreeSlot(t *testing.T) {
	setup := func(t *testing.T, slots int) (*Dispatcher, *Repo, *dueRound) {
		t.Helper()
		r := NewRepo(t.TempDir(), &config.Repo{})
		r.BD = emptyRefineStore{}
		d := New(&config.Global{Cap: slots, RepoCap: slots}, []*Repo{r}, nil, nil, nil)
		due := d.refineDue(t.Context(), r, &config.Control{Refine: []string{controlKey(r)}}, true)
		if due == nil {
			t.Fatal("refineDue = nil, want a due forced round")
		}
		return d, r, due
	}

	t.Run("refineDue waits while a planning round holds the repo", func(t *testing.T) {
		r := NewRepo(t.TempDir(), &config.Repo{})
		r.BD = emptyRefineStore{}
		d := New(&config.Global{Cap: 2, RepoCap: 2}, []*Repo{r}, nil, nil, nil)
		d.planning[r.Name] = &planningRun{}
		if due := d.refineDue(t.Context(), r, &config.Control{Refine: []string{controlKey(r)}}, true); due != nil {
			t.Errorf("refineDue = %+v while a planning round holds the repo, want nil", due)
		}
	})

	t.Run("maybeRefine waits when a planning round started since refineDue", func(t *testing.T) {
		d, r, due := setup(t, 2)
		d.planning[r.Name] = &planningRun{}
		d.maybeRefine(t.Context(), r, due, "")
		evs, err := r.Log.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 0 {
			t.Errorf("events = %+v, want no round started", evs)
		}
	})

	t.Run("maybeRefine waits when the last slot filled since refineDue", func(t *testing.T) {
		d, r, due := setup(t, 1)
		d.runs["r-1"] = &liveRun{repo: r}
		d.maybeRefine(t.Context(), r, due, "")
		evs, err := r.Log.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 0 {
			t.Errorf("events = %+v, want no round started", evs)
		}
	})

	t.Run("TurnBuild records RefineWaited even when the slot is full", func(t *testing.T) {
		d, r, due := setup(t, 1)
		d.runs["r-1"] = &liveRun{repo: r}
		d.maybeRefine(t.Context(), r, due, pipeline.TurnBuild)
		evs, err := r.Log.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 || evs[0].Event != events.RefineWaited {
			t.Errorf("events = %+v, want one %s", evs, events.RefineWaited)
		}
	})
}
