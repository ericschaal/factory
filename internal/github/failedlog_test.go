package github

import (
	"strings"
	"testing"
)

func TestFailedLogBoundsDiagnosticBytes(t *testing.T) {
	stdout := "test\tRun go test\t" + strings.Repeat("x", 2<<20) + "\n"
	gh, _ := newFake(t, map[string]string{"'run view 9 --log-failed'": stdout})
	log, err := gh.FailedLog(t.Context(), 9, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) > failedLogBytes || !strings.Contains(log, "== test\n") || !strings.HasSuffix(log, " …") {
		t.Fatalf("one-line diagnostic returned %d bytes", len(log))
	}
}

func TestFailedWorkflowLogKeepsNewestWithinByteBudget(t *testing.T) {
	l := failedWorkflowLog{lines: 10, jobs: make(map[string]*failedJobLog)}
	write := func(p string) {
		for i := 0; i < len(p); i += 13 {
			end := min(len(p), i+13)
			if n, err := l.Write([]byte(p[i:end])); n != end-i || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
	}
	for range 12 {
		write("go\tstep\t" + strings.Repeat("x", 3000) + "\n")
	}
	write("go\tstep\tfinal line without newline")
	l.completeLine()
	if got := l.text(); len(got) > failedJobBytes+len("== go\n") || !strings.HasSuffix(got, "final line without newline") {
		t.Fatalf("job log has %d bytes and lost its tail: %v", len(got), !strings.HasSuffix(got, "final line without newline"))
	}
}
