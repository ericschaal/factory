package dispatch

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/github"
)

type failedLogGitHub struct {
	GitHub
	calls []int64
	log   string
}

func (f *failedLogGitHub) FailedLog(_ context.Context, id int64, _ int) (string, error) {
	f.calls = append(f.calls, id)
	return f.log, nil
}

func TestFailedChecksFetchesEachWorkflowOnce(t *testing.T) {
	f := &failedLogGitHub{log: "a workflow failed"}
	r := &Repo{GH: f}
	pr := &github.PR{Checks: []github.Check{
		{Name: "linux", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://example.test/actions/runs/99/job/1"},
		{Name: "darwin", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://example.test/actions/runs/99/job/2"},
	}}
	got := new(Dispatcher).failedChecks(t.Context(), r, pr)
	if len(got) != 2 || len(f.calls) != 1 || got[0].Log != f.log || got[1].Log != "" || got[1].Link == "" {
		t.Fatalf("check diagnostics = %+v after %v; want two links and one workflow log", got, f.calls)
	}
}

func TestFailedChecksReuseOnlyTheInspectedJob(t *testing.T) {
	const workflow = "https://example.test/actions/runs/99/job/"
	f := &failedLogGitHub{log: "new failure"}
	r := &Repo{GH: f, failedLogs: map[string]string{workflow + "1": "earlier failure"}}
	pr := &github.PR{Checks: []github.Check{{Name: "test", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: workflow + "1"}}}
	d := new(Dispatcher)
	if got := d.failedChecks(t.Context(), r, pr); len(f.calls) != 0 || got[0].Log != "earlier failure" {
		t.Fatalf("reread the job during handoff: %+v, calls %v", got, f.calls)
	}
	pr.Checks[0].DetailsURL = workflow + "2"
	if got := d.failedChecks(t.Context(), r, pr); len(f.calls) != 1 || got[0].Log != f.log {
		t.Fatalf("did not read the rerun: %+v, calls %v", got, f.calls)
	}
}

func TestFailedChecksBoundsAggregateDiagnostics(t *testing.T) {
	f := &failedLogGitHub{log: strings.Repeat("x", 64<<10)}
	r := &Repo{GH: f}
	var pr github.PR
	for i := 1; i <= 4; i++ {
		pr.Checks = append(pr.Checks, github.Check{
			Name: fmt.Sprintf("job-%d", i), Status: "COMPLETED", Conclusion: "FAILURE",
			DetailsURL: fmt.Sprintf("https://example.test/actions/runs/%d/job/1", i),
		})
	}
	got := new(Dispatcher).failedChecks(t.Context(), r, &pr)
	if len(got) != 4 || len(f.calls) != 2 || got[2].Log != "" || got[2].Link == "" {
		t.Fatalf("got %d check summaries and %d fetches; want 4 summaries and 2 fetches", len(got), len(f.calls))
	}
}
