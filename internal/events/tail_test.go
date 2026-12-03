package events

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestReadFromMissingFile(t *testing.T) {
	evs, off, err := ReadFrom(filepath.Join(t.TempDir(), "events.jsonl"), 7)
	if err != nil || len(evs) != 0 || off != 7 {
		t.Fatalf("ReadFrom(missing, 7) = %v, %d, %v; want none, 7, nil", evs, off, err)
	}
}

// TestReadFromFollowsAppends appends to one file step by step, as the
// dispatcher does, and reads from the offset the previous step returned.
func TestReadFromFollowsAppends(t *testing.T) {
	const (
		one     = `{"event":"run.started","bead":"demo-1"}` + "\n"
		twoHead = `{"event":"ci.passed",`
		twoTail = `"bead":"demo-2"}` + "\n"
	)
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name    string
		append  string
		want    []string // beads of the events returned
		wantOff int64
	}{
		{"no new data", "", nil, 0},
		{"one whole line", one, []string{"demo-1"}, int64(len(one))},
		{"partial line waits", twoHead, nil, int64(len(one))},
		{"partial line completed", twoTail, []string{"demo-2"}, int64(len(one + twoHead + twoTail))},
		{"nothing after the completed line", "", nil, int64(len(one + twoHead + twoTail))},
	}
	var off int64
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(s.append); err != nil {
				t.Fatal(err)
			}
			f.Close()

			evs, next, err := ReadFrom(path, off)
			if err != nil {
				t.Fatalf("ReadFrom: %v", err)
			}
			var got []string
			for _, e := range evs {
				got = append(got, e.Bead)
			}
			if !slices.Equal(got, s.want) {
				t.Errorf("beads = %v; want %v", got, s.want)
			}
			if next != s.wantOff {
				t.Errorf("offset = %d; want %d", next, s.wantOff)
			}
			off = next
		})
	}
}

func TestReadFromWholeLineThenPartial(t *testing.T) {
	const whole = `{"event":"run.started","bead":"demo-1"}` + "\n"
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(whole+`{"event":"ci.pa`), 0o644); err != nil {
		t.Fatal(err)
	}
	evs, off, err := ReadFrom(path, 0)
	if err != nil {
		t.Fatalf("ReadFrom: %v", err)
	}
	if len(evs) != 1 || evs[0].Bead != "demo-1" {
		t.Errorf("events = %+v; want only demo-1", evs)
	}
	if off != int64(len(whole)) {
		t.Errorf("offset = %d; want %d, just after the whole line", off, len(whole))
	}
}
