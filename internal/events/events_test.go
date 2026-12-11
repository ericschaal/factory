package events

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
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

func TestOnceRetriesAfterAppendFailure(t *testing.T) {
	repo := t.TempDir()
	l := Open(repo, "demo")
	path := Path(repo)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	e := Event{Bead: "demo-1", Event: PRMerged, Detail: "example"}
	if added, err := l.Once(e); added || err == nil {
		t.Fatalf("Once while path is a directory = %v, %v; want false and an error", added, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if added, err := l.Once(e); !added || err != nil {
		t.Fatalf("Once after append failure = %v, %v; want true, nil", added, err)
	}
}

func TestOnceConcurrent(t *testing.T) {
	repo := t.TempDir()
	l := Open(repo, "demo")
	e := Event{Bead: "demo-1", Event: PRMerged, Detail: "example"}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 32 {
		wg.Go(func() {
			<-start
			if _, err := l.Once(e); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	evs, err := Read(Path(repo))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 {
		t.Errorf("log has %d events; want 1", len(evs))
	}
}

func TestOnceRepairsUnterminatedTail(t *testing.T) {
	for _, suffix := range []string{
		`{"event":"pr.merged"`,
		`{"event":"pr.merged","bead":"demo-2"}`,
	} {
		t.Run(suffix, func(t *testing.T) {
			repo := t.TempDir()
			path := Path(repo)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tailOne+suffix), 0o600); err != nil {
				t.Fatal(err)
			}
			l := Open(repo, "demo")
			e := Event{Bead: "demo-2", Event: PRMerged, Detail: "example"}
			if added, err := l.Once(e); !added || err != nil {
				t.Fatalf("Once after interrupted append = %v, %v; want true, nil", added, err)
			}
			got, err := Read(path)
			if err != nil || len(got) != 2 || got[0].Bead != "demo-1" || got[1].Detail != e.Detail {
				t.Fatalf("historical replay got %d events, error %v; want old and new records", len(got), err)
			}
			follow, _, err := ReadFrom(path, int64(len(tailOne)))
			if err != nil || len(follow) != 1 || follow[0].Detail != e.Detail {
				t.Fatalf("following got %d events, error %v; want the newly appended record", len(follow), err)
			}
		})
	}
}

func TestAppendRecordAtSizeLimitReplays(t *testing.T) {
	repo := t.TempDir()
	at := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
	l := openAt(t, repo, at)
	e := Event{Bead: "demo-1", Event: RunStarted, Time: at, Repo: l.repo, Version: Build, Detail: "x"}
	oneByte, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	e.Detail = strings.Repeat("x", maxRecordBytes-len(oneByte))
	if err := l.Add(e); err != nil {
		t.Fatal(err)
	}
	rows, err := Read(Path(repo))
	if err != nil || len(rows) != 1 || len(rows[0].Detail) != len(e.Detail) {
		t.Fatalf("boundary record: read %d events, error %v", len(rows), err)
	}
	e.Detail += "x"
	if err := l.Add(e); err == nil {
		t.Fatal("accepted a record one byte over the limit")
	}
}

func TestAddRejectsOversizedRecord(t *testing.T) {
	repo := t.TempDir()
	l := Open(repo, "demo")
	e := Event{Bead: "demo-1", Event: BriefUpdated, Detail: strings.Repeat("x", 1<<20)}
	if err := l.Add(e); err == nil {
		t.Fatal("Add accepted a record too large for replay")
	}
	if l.Seen(e.Bead, e.Event, e.Detail) {
		t.Fatal("an oversized event was indexed")
	}
	if _, err := os.Stat(Path(repo)); !os.IsNotExist(err) {
		t.Fatalf("oversized event created a log: %v", err)
	}
}

func TestSeenEventAcrossReopen(t *testing.T) {
	repo := t.TempDir()
	at := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)

	l := openAt(t, repo, at)
	if l.SeenEvent("demo-1", BeadFiled) {
		t.Fatalf("SeenEvent before Add = true; want false")
	}
	if err := l.Add(Event{Bead: "demo-1", Event: BeadFiled, Detail: "stage:implement"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	reopened := openAt(t, repo, at.Add(time.Hour))
	for name, log := range map[string]*Log{"live": l, "reopened": reopened} {
		t.Run(name, func(t *testing.T) {
			if !log.SeenEvent("demo-1", BeadFiled) {
				t.Errorf("SeenEvent(demo-1, bead.filed) = false; want true")
			}
			if log.SeenEvent("demo-1", DropRequested) {
				t.Errorf("SeenEvent(demo-1, drop.requested) = true; want false")
			}
			if log.SeenEvent("demo-2", BeadFiled) {
				t.Errorf("SeenEvent(demo-2, bead.filed) = true; want false")
			}
		})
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

func TestReadSkipsBlankAndMalformedLines(t *testing.T) {
	evs, err := Read(filepath.Join("testdata", "mixed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"demo-1", "demo-2"}
	if len(evs) != len(want) {
		t.Fatalf("Read kept %d events; want %d: %+v", len(evs), len(want), evs)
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

func TestFormatShowsCost(t *testing.T) {
	at := time.Date(2026, 12, 3, 9, 30, 0, 0, time.Local)
	for _, tt := range []struct {
		name string
		u    *agentrun.Usage
		want string
	}{
		{"cost", &agentrun.Usage{CostUSD: 0.4249, CacheRead: 9}, "09:30 factory f-1  run.ended  stage:ci (claude:m) $0.42"},
		{"unpriced", &agentrun.Usage{CacheRead: 9, Unpriced: true}, "09:30 factory f-1  run.ended  stage:ci (claude:m)"},
		{"none", nil, "09:30 factory f-1  run.ended  stage:ci (claude:m)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := Event{Time: at, Repo: "factory", Bead: "f-1", Event: RunEnded, Detail: "stage:ci", Model: "claude:m", Usage: tt.u}
			if got := Format(e); got != tt.want {
				t.Errorf("Format = %q, want %q", got, tt.want)
			}
		})
	}
}

// LastStarts keeps each model's latest run.started, refine.started,
// audit.started and retro.started apart, from the file and from what is added after.
func TestLastStarts(t *testing.T) {
	repo := t.TempDir()
	at := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
	l := openAt(t, repo, at)
	for _, e := range []Event{
		{Event: RunStarted, Model: "claude:a"},
		{Event: RunStarted, Model: "agy:b", Time: at.Add(-time.Hour)},
		{Event: RunEnded, Model: "agy:b", Time: at.Add(time.Hour)},
		{Event: RunStarted},
		{Event: RefineStarted, Model: "codex:c", Time: at.Add(2 * time.Hour)},
		{Event: AuditStarted, Model: "agy:b", Time: at.Add(-time.Minute)},
		{Event: RefineEnded, Model: "claude:a", Time: at.Add(time.Hour)},
		{Event: RetroStarted, Model: "claude:a", Time: at.Add(3 * time.Hour)},
	} {
		if err := l.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	runs := map[string]time.Time{"claude:a": at, "agy:b": at.Add(-time.Hour)}
	refines := map[string]time.Time{"codex:c": at.Add(2 * time.Hour)}
	audits := map[string]time.Time{"agy:b": at.Add(-time.Minute)}
	retros := map[string]time.Time{"claude:a": at.Add(3 * time.Hour)}
	reopened := Open(repo, "demo")
	for name, c := range map[string]struct{ got, want map[string]time.Time }{
		"runs added":       {l.LastStarts(RunStarted), runs},
		"runs reopened":    {reopened.LastStarts(RunStarted), runs},
		"refines added":    {l.LastStarts(RefineStarted), refines},
		"refines reopened": {reopened.LastStarts(RefineStarted), refines},
		"audits added":     {l.LastStarts(AuditStarted), audits},
		"audits reopened":  {reopened.LastStarts(AuditStarted), audits},
		"retros reopened":  {reopened.LastStarts(RetroStarted), retros},
		"not a start":      {l.LastStarts(RefineEnded), map[string]time.Time{}},
	} {
		got, want := c.got, c.want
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

func TestRevision(t *testing.T) {
	for in, want := range map[string]string{
		"v0.0.0-20261204120000-f8ca81f1a2b3":       "f8ca81f1a2b3",
		"v1.2.4-0.20261204120000-f8ca81f1a2b3":     "f8ca81f1a2b3",
		"v1.2.3-pre.0.20261204120000-f8ca81f1a2b3": "f8ca81f1a2b3",
		"v1.2.3":  "v1.2.3",
		"(devel)": "",
		"":        "",
	} {
		t.Run(in, func(t *testing.T) {
			if got := Revision(in); got != want {
				t.Errorf("Revision(%q) = %q, want %q", in, got, want)
			}
		})
	}
}

func TestReadBead(t *testing.T) {
	cases := []struct {
		name string
		line string
		want []string // the events kept, by name
	}{
		{"its own event", `{"bead":"b-1","event":"ci.failed"}`, []string{CIFailed}},
		{"another bead's event", `{"bead":"b-2","event":"ci.failed"}`, nil},
		{"id only in another field", `{"bead":"b-2","event":"bead.unreadied","detail":"b-1"}`, nil},
		{"malformed line with the id", `{"bead":"b-1","event":`, nil},
		// The id escaped in JSON decodes to b-1, so only the byte check
		// skipping the line keeps it out.
		{"line not mentioning the id is not decoded", `{"bead":"b\u002d1","event":"ci.failed"}`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			if err := os.WriteFile(path, []byte(c.line+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			evs, err := ReadBead(path, "b-1")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range evs {
				got = append(got, e.Event)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("ReadBead kept %v; want %v", got, c.want)
			}
		})
	}
}

func TestReadBeadMissingFile(t *testing.T) {
	evs, err := ReadBead(filepath.Join(t.TempDir(), "missing.jsonl"), "b-1")
	if err != nil || evs != nil {
		t.Errorf("ReadBead(missing) = %v, %v; want nil, nil", evs, err)
	}
}
