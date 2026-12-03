package events

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// openAt opens repo's log with its clock fixed at now.
func openAt(t *testing.T, repo string, now time.Time) *Log {
	t.Helper()
	l := Open(repo, "demo")
	l.now = func() time.Time { return now }
	return l
}

func TestOnceDeduplicatesAcrossReopen(t *testing.T) {
	repo := t.TempDir()
	at := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
	e := Event{Bead: "demo-1", Event: CIFailed, Detail: "2 tests"}

	l := openAt(t, repo, at)
	added, err := l.Once(e)
	if err != nil || !added {
		t.Fatalf("first Once = %v, %v; want true, nil", added, err)
	}
	added, err = l.Once(e)
	if err != nil || added {
		t.Fatalf("second Once = %v, %v; want false, nil", added, err)
	}

	reopened := openAt(t, repo, at.Add(time.Hour))
	if !reopened.Seen(e.Bead, e.Event, e.Detail) {
		t.Errorf("Seen after reopen = false; want true")
	}
	added, err = reopened.Once(e)
	if err != nil || added {
		t.Fatalf("Once after reopen = %v, %v; want false, nil", added, err)
	}

	evs, err := Read(Path(repo))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(evs) != 1 {
		t.Errorf("log has %d events; want 1", len(evs))
	}
}

func TestOpenSetsFirstToOldestEvent(t *testing.T) {
	repo := t.TempDir()
	oldest := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

	l := openAt(t, repo, oldest)
	if err := l.Add(Event{Bead: "demo-1", Event: BeadFiled}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	l.now = func() time.Time { return oldest.Add(48 * time.Hour) }
	if err := l.Add(Event{Bead: "demo-1", Event: RunStarted}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if got := Open(repo, "demo").First; !got.Equal(oldest) {
		t.Errorf("First = %v; want %v", got, oldest)
	}
}

func TestReadMissingFile(t *testing.T) {
	evs, err := Read(filepath.Join(t.TempDir(), "missing.jsonl"))
	if err != nil || evs != nil {
		t.Errorf("Read(missing) = %v, %v; want nil, nil", evs, err)
	}
}

func TestDecodeSkipsBlankAndMalformedLines(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "mixed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	evs := Decode(b)
	want := []string{"demo-1", "demo-2"}
	if len(evs) != len(want) {
		t.Fatalf("Decode kept %d events; want %d: %+v", len(evs), len(want), evs)
	}
	for i, bead := range want {
		if evs[i].Bead != bead {
			t.Errorf("event %d bead = %q; want %q", i, evs[i].Bead, bead)
		}
	}
}

func TestFilterMatch(t *testing.T) {
	failed := Event{Bead: "demo-1", Event: CIFailed}
	cases := []struct {
		name   string
		filter Filter
		want   bool
	}{
		{"empty matches all", Filter{}, true},
		{"bead match", Filter{Bead: "demo-1"}, true},
		{"bead mismatch", Filter{Bead: "demo-2"}, false},
		{"event prefix", Filter{Event: "ci"}, true},
		{"event exact", Filter{Event: CIFailed}, true},
		{"event mismatch", Filter{Event: "pr"}, false},
		{"bead and event match", Filter{Bead: "demo-1", Event: "ci"}, true},
		{"bead mismatch with event match", Filter{Bead: "demo-2", Event: "ci"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.filter.Match(failed); got != c.want {
				t.Errorf("%+v.Match(%+v) = %v; want %v", c.filter, failed, got, c.want)
			}
		})
	}
}

// LastStarts keeps each model's latest run.started, from the file and from
// what is added after.
func TestLastStarts(t *testing.T) {
	repo := t.TempDir()
	at := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
	l := openAt(t, repo, at)
	for _, e := range []Event{
		{Event: RunStarted, Model: "claude:a"},
		{Event: RunStarted, Model: "agy:b", Time: at.Add(-time.Hour)},
		{Event: RunEnded, Model: "agy:b", Time: at.Add(time.Hour)},
		{Event: RunStarted},
	} {
		if err := l.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]time.Time{"claude:a": at, "agy:b": at.Add(-time.Hour)}
	for name, got := range map[string]map[string]time.Time{"added": l.LastStarts(), "reopened": Open(repo, "demo").LastStarts()} {
		t.Run(name, func(t *testing.T) {
			if len(got) != len(want) {
				t.Fatalf("LastStarts = %v; want %v", got, want)
			}
			for m, w := range want {
				if !got[m].Equal(w) {
					t.Errorf("LastStarts[%s] = %v; want %v", m, got[m], w)
				}
			}
		})
	}
}
