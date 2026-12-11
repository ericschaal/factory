package dispatch

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/pipeline"
)

// The snapshot is rewritten when the line changes, or to refresh its time
// once a minute, and the board's stamp moves with it.
func TestSaveLine(t *testing.T) {
	dir := t.TempDir()
	b := boardRepo{&Repo{Name: "app", Path: dir}}
	if loadLine(dir) != nil || b.Stamp() != "" {
		t.Fatalf("no snapshot yet: %v %q", loadLine(dir), b.Stamp())
	}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s := pipeline.LineSnapshot{V: pipeline.LineVersion, Time: t0, Line: []pipeline.LineRow{{ID: "a", Next: pipeline.StepMerge}}, Outside: []pipeline.LineRow{}}
	save := func(s pipeline.LineSnapshot) {
		t.Helper()
		if err := saveLine(dir, s); err != nil {
			t.Fatal(err)
		}
	}
	save(s)
	got := loadLine(dir)
	if got == nil || !got.Same(s) || !got.Time.Equal(t0) {
		t.Fatalf("loaded %+v", got)
	}
	stamp := b.Stamp()
	if stamp == "" {
		t.Fatal("no stamp for a saved snapshot")
	}

	s.Time = t0.Add(30 * time.Second)
	save(s)
	if got := loadLine(dir); !got.Time.Equal(t0) {
		t.Errorf("unchanged line rewritten: %v", got.Time)
	}
	s.Line[0].Next = pipeline.StepUpdate
	save(s)
	if got := loadLine(dir); got.Line[0].Next != pipeline.StepUpdate {
		t.Errorf("changed line not saved: %+v", got)
	}
	// The stamp moves with the file's time.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(linePath(dir), later, later); err != nil {
		t.Fatal(err)
	}
	if b.Stamp() == stamp {
		t.Error("stamp did not move with the snapshot")
	}
}

// A file that is not a whole snapshot of this version is not read: the
// board shows no block rather than rows it cannot draw.
func TestLoadLineRejects(t *testing.T) {
	cases := []struct{ name, file string }{
		{"another version", `{"v":99,"time":"2026-12-01T12:00:00Z","line":[],"outside":[]}`},
		{"no time", `{"v":1,"line":[],"outside":[]}`},
		{"null line", `{"v":1,"time":"2026-12-01T12:00:00Z","line":null,"outside":[]}`},
		{"no outside", `{"v":1,"time":"2026-12-01T12:00:00Z","line":[]}`},
		{"not JSON", `{"v":1,`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(linePath(dir)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(linePath(dir), []byte(c.file), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := loadLine(dir); got != nil {
				t.Errorf("read %+v", got)
			}
		})
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(linePath(dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(linePath(dir), []byte(`{"v":1,"time":"2026-12-01T12:00:00Z","line":[],"outside":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if loadLine(dir) == nil {
		t.Error("a whole empty snapshot is not read")
	}
}
