package container

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// afterReview runs the review once, keeps its report, and runs the command
// after it; a failed review or one with no report stops the run.
func TestAfterReview(t *testing.T) {
	for _, tool := range []string{"sh", "bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	run := func(t *testing.T, report string, review []string, filter string) (string, error) {
		t.Helper()
		args := afterReview(report, review, filter, "sh", "-c", `echo "main sees: $(cat "$0")"`, report)
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		return string(out), err
	}
	cases := []struct {
		name    string
		before  string // the report already there
		draft   string
		review  string // the review's shell
		filter  string
		want    string // in the output
		wantErr bool
		report  string // the report after the run
	}{
		{name: "writes its own report", review: `printf progress; echo found > "$F"`, want: "progress\n" + ReviewReady + "\nmain sees: found", report: "found\n"},
		{name: "last JSON result", review: `echo '{"type":"init"}'; echo '{"type": "result","r":"x"}'; echo '{"type":"other"}'`,
			filter: `last(inputs | select(.type == "result")) | .r`, want: "main sees: x", report: "x\n"},
		{name: "kept from an earlier start", before: "earlier\n", review: `echo ran; exit 9`, want: "main sees: earlier", report: "earlier\n"},
		{name: "whitespace is not a report", review: `echo "   " > "$F"`, want: "left no report", wantErr: true},
		{name: "unfinished draft is not reused", draft: "cut off", review: `echo nothing`, want: "left no report", wantErr: true},
		{name: "failed review", review: `echo partial > "$F"; echo boom >&2; exit 3`, want: "boom", wantErr: true},
		{name: "failed stream", review: `echo '{"r":"partial"}'; exit 3`, filter: `inputs.r`, want: "partial", wantErr: true},
		{name: "no report", review: `echo nothing`, want: "left no report", wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The report's folder may not be there yet: a run with no
			// inputs has none.
			report := filepath.Join(t.TempDir(), "in", "review-report")
			for path, content := range map[string]string{report: c.before, report + ".part": c.draft} {
				if content == "" {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("F", report+".part")
			out, err := run(t, report, []string{"sh", "-c", c.review}, c.filter)
			if (err != nil) != c.wantErr {
				t.Fatalf("err %v, want error %v\n%s", err, c.wantErr, out)
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("output %q, want it to hold %q", out, c.want)
			}
			if !strings.HasPrefix(out, ReviewStarted+"\n") || strings.Contains(out, "\n"+ReviewReady+"\n") == c.wantErr {
				t.Errorf("wrong review boundaries in %q", out)
			}
			b, _ := os.ReadFile(report)
			if string(b) != c.report {
				t.Errorf("report %q, want %q", b, c.report)
			}
			if strings.Contains(out, "main sees") == c.wantErr {
				t.Errorf("the command ran: %v, want %v", !c.wantErr, c.wantErr)
			}
		})
	}
}

func TestResumeAfterReview(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	for name, c := range map[string]struct {
		report  string // "" for none
		want    string
		wantErr bool
	}{
		"report there": {report: "found\n", want: "resumed"},
		"blank report": {report: " \n", want: NoReviewToResume, wantErr: true},
		"no report":    {want: NoReviewToResume, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "review-report")
			if c.report != "" {
				if err := os.WriteFile(report, []byte(c.report), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			args := resumeAfterReview(report, "echo", "resumed")
			out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
			if (err != nil) != c.wantErr || !strings.Contains(string(out), c.want) {
				t.Errorf("output %q, error %v; want %q, error %v", out, err, c.want, c.wantErr)
			}
		})
	}
}
