package dispatch

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
)

// A limit a run extended in the control file after the tick's snapshot
// survives resumeAfterLimit; a limit that has reset in the file is cleared.
func TestResumeAfterLimitKeepsLimitExtendedSinceSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	repo := t.TempDir()
	d := &Dispatcher{Control: config.ControlFile(filepath.Join(t.TempDir(), "state.json")), Now: func() time.Time { return now }, Out: io.Discard,
		Repos: []*Repo{{Name: "r", Path: repo, Log: events.Open(repo, "r")}}}

	snapshot := &config.Control{Cap: 1, LimitUntil: map[string]time.Time{
		"claude": now.Add(-time.Minute), "other": now.Add(-time.Minute)}}
	// After the snapshot, a run hit claude's limit again.
	if _, err := d.Control.Update(func(c *config.Control) {
		c.LimitUntil = map[string]time.Time{"claude": now.Add(time.Hour), "other": now.Add(-time.Minute)}
	}); err != nil {
		t.Fatal(err)
	}

	d.resumeAfterLimit(context.Background(), snapshot)

	c, err := d.Control.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.LimitUntil["claude"].Equal(now.Add(time.Hour)) || !c.LimitUntil["other"].IsZero() {
		t.Errorf("control limits %v, want claude's new limit only", c.LimitUntil)
	}
	if _, ok := snapshot.LimitUntil["claude"]; !ok {
		t.Errorf("claude removed from the snapshot")
	}
	if _, ok := snapshot.LimitUntil["other"]; ok {
		t.Errorf("other still in the snapshot")
	}
	evs, err := events.Read(events.Path(repo))
	if err != nil {
		t.Fatal(err)
	}
	var resumed []string
	for _, e := range evs {
		if e.Event == events.FactoryResumed {
			resumed = append(resumed, e.Detail)
		}
	}
	if len(resumed) != 1 || resumed[0] != "other usage limit reset" {
		t.Errorf("resumed events %v, want only other's reset", resumed)
	}
}
