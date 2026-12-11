package dispatch

import (
	"os"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
)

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
	if last := d.lastRefine(r); last.Run != run || !last.Ended.IsZero() {
		t.Fatalf("recorded the previous refinement as ended: %+v", last)
	}

	if err := os.Remove(pidPath(r, run)); err != nil {
		t.Fatal(err)
	}
	d.refineDue(t.Context(), r, &config.Control{}, false)
	if last := d.lastRefine(r); last.Ended.IsZero() {
		t.Fatal("did not end the lost round after confirming teardown")
	}
}
