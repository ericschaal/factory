package dispatch

import (
	"testing"

	"github.com/ericschaal/factory/internal/events"
)

func TestReportProblem(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Name: "app", Path: dir, Log: events.Open(dir, "app")}
	var last string
	for _, raw := range []string{
		`{"verdict":"merge"}`,                                   // no problem
		`{"verdict":"merge","problem":"  "}`,                    // blank
		`{"verdict":"merge","problem":"gh returned no checks"}`, // logged
		`{"verdict":"merge","problem":"gh returned no checks"}`, // a repair turn repeating it
		`not json`,
		`{"problem":"the test command is missing"}`, // a new one
	} {
		reportProblem(r, events.Event{Bead: "app-1", Run: "run-1"}, []byte(raw), &last)
	}
	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range evs {
		if e.Event != events.RunProblem || e.Bead != "app-1" || e.Run != "run-1" {
			t.Errorf("event %+v, want run.problem on app-1's run-1", e)
		}
		got = append(got, e.Detail)
	}
	want := []string{"gh returned no checks", "the test command is missing"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("logged %q, want %q", got, want)
	}
}
