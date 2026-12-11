package events

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	tailOne     = `{"event":"run.started","bead":"demo-1"}` + "\n"
	tailTwoHead = `{"event":"ci.passed",`
	tailTwoTail = `"bead":"demo-2"}` + "\n"
)

func beads(evs []Event) []string {
	var got []string
	for _, e := range evs {
		got = append(got, e.Bead)
	}
	return got
}

func TestReadFromMissingFile(t *testing.T) {
	evs, off, err := ReadFrom(filepath.Join(t.TempDir(), "events.jsonl"), 7)
	if err != nil || len(evs) != 0 || off != 7 {
		t.Fatalf("ReadFrom(missing, 7) = %v, %d, %v; want none, 7, nil", evs, off, err)
	}
}

func TestReadFrom(t *testing.T) {
	cases := []struct {
		name    string
		content string
		off     int64
		want    []string // beads of the events returned
		wantOff int64
	}{
		{"empty file", "", 0, nil, 0},
		{"no new data", tailOne, int64(len(tailOne)), nil, int64(len(tailOne))},
		{"one whole line", tailOne, 0, []string{"demo-1"}, int64(len(tailOne))},
		{"whole line then partial", tailOne + tailTwoHead, 0, []string{"demo-1"}, int64(len(tailOne))},
		{"only a partial line", tailOne + tailTwoHead, int64(len(tailOne)), nil, int64(len(tailOne))},
		{"partial line completed", tailOne + tailTwoHead + tailTwoTail, int64(len(tailOne)), []string{"demo-2"}, int64(len(tailOne + tailTwoHead + tailTwoTail))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			if err := os.WriteFile(path, []byte(c.content), 0o644); err != nil {
				t.Fatal(err)
			}
			evs, off, err := ReadFrom(path, c.off)
			if err != nil {
				t.Fatalf("ReadFrom: %v", err)
			}
			if got := beads(evs); !slices.Equal(got, c.want) {
				t.Errorf("beads = %v; want %v", got, c.want)
			}
			if off != c.wantOff {
				t.Errorf("offset = %d; want %d", off, c.wantOff)
			}
		})
	}
}

// TestReadFromFollowsAppends appends to one file step by step, as the
// dispatcher does, and reads from the offset the previous step returned. The
// steps depend on each other, so they run in order rather than as subtests.
func TestReadFromFollowsAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name    string
		append  string
		want    []string
		wantOff int64
	}{
		{"no new data", "", nil, 0},
		{"one whole line", tailOne, []string{"demo-1"}, int64(len(tailOne))},
		{"partial line waits", tailTwoHead, nil, int64(len(tailOne))},
		{"partial line completed", tailTwoTail, []string{"demo-2"}, int64(len(tailOne + tailTwoHead + tailTwoTail))},
		{"nothing after the completed line", "", nil, int64(len(tailOne + tailTwoHead + tailTwoTail))},
	}
	var off int64
	for _, s := range steps {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(s.append)
		f.Close()
		if err != nil {
			t.Fatalf("%s: append: %v", s.name, err)
		}
		evs, next, err := ReadFrom(path, off)
		if err != nil {
			t.Fatalf("%s: ReadFrom: %v", s.name, err)
		}
		if got := beads(evs); !slices.Equal(got, s.want) {
			t.Errorf("%s: beads = %v; want %v", s.name, got, s.want)
		}
		if next != s.wantOff {
			t.Errorf("%s: offset = %d; want %d", s.name, next, s.wantOff)
		}
		off = next
	}
}

func TestOversizedRecordKeepsFollowingEventsReadable(t *testing.T) {
	repo := t.TempDir()
	path := Path(repo)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	oversize := `{"event":"brief.updated","detail":"` + strings.Repeat("x", maxRecordBytes) + `"}` + "\n"
	content := tailOne + oversize + tailTwoHead + tailTwoTail
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{"demo-1", "demo-2"}
	got, err := Read(path)
	if err == nil || !slices.Equal(beads(got), want) {
		t.Errorf("Read = %v, %v; want both valid events and a size warning", beads(got), err)
	}
	got, off, err := ReadFrom(path, int64(len(tailOne)))
	if err == nil || off != int64(len(content)) || !slices.Equal(beads(got), want[1:]) {
		t.Errorf("ReadFrom = %v, %d, %v; want second event, end offset, and a size warning", beads(got), off, err)
	}

	l := Open(repo, "demo")
	if !l.SeenEvent("demo-2", CIPassed) {
		t.Error("Open did not index the event after the oversized record")
	}
	got, err = l.ReadBead("demo-2")
	if err != nil || !slices.Equal(beads(got), want[1:]) {
		t.Errorf("Log.ReadBead = %v, %v; want second event and no fatal error", beads(got), err)
	}
}
