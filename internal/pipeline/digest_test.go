package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

var digestNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func digestHist(ago time.Duration, extra string) *runrec.History {
	text := "factory-run v1\nrun: r\nskill: implement-bead\nmode: new\nmodel: m\nsession: s\nstarted: x\nended: x\noutcome: needs-human\npr: none\nhead: none\nhandoff: h\n" + extra
	return runrec.NewHistory([]runrec.Comment{{Text: text, Created: digestNow.Add(-ago)}})
}

func TestBuildDigest(t *testing.T) {
	ci := func(names ...string) *github.PR {
		pr := &github.PR{}
		for _, n := range names {
			pr.Checks = append(pr.Checks, github.Check{Name: n, Status: "COMPLETED", Conclusion: "SUCCESS"})
		}
		return pr
	}
	mk := func(id, stage string, status string, extra ...string) beads.Bead {
		return beads.Bead{ID: id, Title: id, Status: status, Labels: append([]string{stage}, extra...), CreatedAt: digestNow.Add(-1000 * time.Hour)}
	}
	open := []DigestBead{
		{Bead: mk("old", "stage:review", "blocked", beads.NeedsHuman), History: digestHist(100*time.Hour, "question: which?")},
		{Bead: mk("older", "stage:ci", "blocked", beads.NeedsHuman), History: digestHist(200*time.Hour, "")},
		{Bead: mk("ci", "stage:ci", "open"), History: digestHist(30*time.Hour, ""), PR: ci("build"), Required: []string{"build", "lint"}},
		{Bead: mk("fresh", "stage:review", "open"), History: digestHist(2*time.Hour, "")},
		{Bead: mk("running", "stage:changes", "in_progress"), History: digestHist(40*time.Hour, "")},
		{Bead: mk("queued", "stage:implement", "open"), History: runrec.NewHistory(nil)},
		{Bead: mk("unstaged", "area:x", "open"), History: digestHist(90*time.Hour, "")},
		{Bead: mk("rev", "stage:review", "open"), History: digestHist(25*time.Hour, "")},
	}
	today := digestNow.Local()
	yesterday := today.Add(-24 * time.Hour)
	evs := []events.Event{
		{Time: today, Event: events.BeadClosed}, {Time: today, Event: events.RunStarted},
		{Time: today, Event: events.RunStarted}, {Time: today, Event: events.Escalated},
		{Time: yesterday, Event: events.RunStarted},
	}
	d := BuildDigest(open, evs, today, digestNow)

	var w, s []string
	for _, x := range d.Waiting {
		w = append(w, x.ID)
	}
	for _, x := range d.Stuck {
		s = append(s, x.ID+": "+x.Reason)
	}
	if got := strings.Join(w, ","); got != "older,old" {
		t.Errorf("waiting = %s", got)
	}
	want := "ci: required checks never reported: lint,rev: waiting for a review"
	if got := strings.Join(s, ","); got != want {
		t.Errorf("stuck = %s", got)
	}
	if d.Closed != 1 || d.Runs != 2 || d.Escalations != 1 {
		t.Errorf("counts = %d %d %d", d.Closed, d.Runs, d.Escalations)
	}
	md := d.Markdown("## Shipped\nPR #1\n## In flight\nx", digestNow)
	for _, sub := range []string{"waiting 8d 8h", "which?", "- Runs: 2", "## Shipped\nPR #1", "## In flight\nx"} {
		if !strings.Contains(md, sub) {
			t.Errorf("markdown lacks %q:\n%s", sub, md)
		}
	}
}

func TestDigestEmpty(t *testing.T) {
	md := BuildDigest(nil, nil, digestNow, digestNow).Markdown("", digestNow)
	if strings.Count(md, "None.") != 4 {
		t.Errorf("want None. in four sections:\n%s", md)
	}
}

func TestMissing(t *testing.T) {
	chk := []github.Check{{Name: "a"}}
	for _, tc := range []struct {
		checks []github.Check
		req    []string
		want   string
	}{
		{chk, []string{"a", "b"}, "b"},
		{chk, []string{"a"}, ""},
		{nil, nil, "(any check)"},
		{chk, nil, ""},
	} {
		if got := strings.Join(github.Missing(tc.checks, tc.req), ","); got != tc.want {
			t.Errorf("Missing(%v,%v) = %q, want %q", tc.checks, tc.req, got, tc.want)
		}
	}
}

func TestDigestProseAndPRError(t *testing.T) {
	for _, tc := range []struct{ name, prose, want string }{
		{"any level and trailing text", "# Shipped today\nA\n# in flight now\nB", "## Shipped\nA\n\n## Waiting"},
		{"no sections keeps raw prose", "Just words.", "## Shipped\nJust words."},
		{"empty", "", "## Shipped\nNone."},
		{"hash-number line is text", "## Shipped\n#17 merged: fix CI\n## In flight\nB", "## Shipped\n#17 merged: fix CI\n\n## Waiting"},
		{"sub-heading stays inside", "## Shipped\nA\n### details\nmore\n## In flight\nB", "## Shipped\nA\n### details\nmore\n\n## Waiting"},
	} {
		if md := (Digest{}).Markdown(tc.prose, digestNow); !strings.Contains(md, tc.want) {
			t.Errorf("%s:\n%s", tc.name, md)
		}
	}
	if md := (Digest{}).Markdown("# Shipped today\nA\n# in flight now\nB", digestNow); !strings.Contains(md, "## In flight\nB") {
		t.Errorf("in flight lost:\n%s", md)
	}
	b := beads.Bead{ID: "x", Labels: []string{"stage:ci"}, Status: "open"}
	d := BuildDigest([]DigestBead{{Bead: b, History: digestHist(30*time.Hour, ""), PRErr: "gh: timeout"}}, nil, digestNow, digestNow)
	if len(d.Stuck) != 1 || d.Stuck[0].Reason != "could not read the PR: gh: timeout" {
		t.Errorf("stuck = %+v", d.Stuck)
	}
}
