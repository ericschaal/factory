package dispatch

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
)

// flakyFollowup is the action the merge line takes once a flaky rerun
// passed at head: file the bead, then say the PR is ready to merge.
func flakyFollowup(from, head string) pipeline.WithFollowups {
	return pipeline.WithFollowups{Head: head, Then: pipeline.ReadyToMerge{Head: head},
		Beads: []pipeline.NewBead{{Title: "Fix flaky CI check: test", Type: "bug", Priority: "2", DiscoveredFrom: from, Description: "flaky"}}}
}

// A bd that cannot list or create beads holds up nothing: the action after
// the filing still runs, and the failure is logged under the repo's name.
func TestFollowupFailureStillActs(t *testing.T) {
	for _, fail := range []string{"list", "create"} {
		t.Run(fail, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bd")
			// Lists no beads, creates t-9, and fails the one command named.
			body := "#!/bin/sh\nfor a; do case $a in\n" + fail + ") echo broken >&2; exit 1;;\n" +
				"list) echo '[]'; exit 0;;\ncreate) echo t-9; exit 0;;\nesac; done\nexit 2\n"
			if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			r := &Repo{Name: "demo", Path: dir, Cfg: &config.Repo{}, BD: &beads.Client{Dir: dir, Bin: bin}, Log: events.Open(dir, "demo")}
			var out bytes.Buffer
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &out)
			d.Now = func() time.Time { return time.Unix(0, 0) }
			v := pipeline.View{Bead: &beads.Bead{ID: "t-1", Title: "flaky"}, PR: &github.PR{URL: "pr", HeadRefOid: "h1"}}

			d.act(context.Background(), r, v, flakyFollowup("t-1", "h1"))

			if !r.Log.Seen("t-1", events.ReadyToMerge, "h1") {
				t.Errorf("the action after the failed filing did not run")
			}
			if log := out.String(); !strings.Contains(log, "demo t-1") || !strings.Contains(log, "broken") {
				t.Errorf("failure not logged with the repo name: %q", log)
			}
			// Nothing is recorded as filed, so the next tick tries again.
			if r.Log.Seen("t-1", events.BeadFiled, "follow-up at h1: Fix flaky CI check: test") {
				t.Errorf("a failed filing was recorded as filed")
			}
		})
	}
}

// A flaky bead is filed once per head: closing it while the PR waits at the
// same head does not file it again.
func TestE2EFlakyFollowupOncePerHead(t *testing.T) {
	h := newHarness(t, 1, false)
	from := h.bead("Source", "s.txt", "s\n")
	v := pipeline.View{Bead: h.show(from), PR: &github.PR{URL: "pr", HeadRefOid: "h1"}}
	flaky := func() []beads.Bead {
		t.Helper()
		all, err := h.bd.List(h.ctx, "open,closed", "")
		if err != nil {
			t.Fatal(err)
		}
		var out []beads.Bead
		for _, b := range all {
			if b.Title == "Fix flaky CI check: test" {
				out = append(out, b)
			}
		}
		return out
	}

	h.d.act(h.ctx, h.r, v, flakyFollowup(from, "h1"))
	filed := flaky()
	if len(filed) != 1 {
		t.Fatalf("want one flaky bead, got %d", len(filed))
	}
	if err := h.bd.Close(h.ctx, filed[0].ID, "eric", "looked at it"); err != nil {
		t.Fatal(err)
	}
	h.d.act(h.ctx, h.r, v, flakyFollowup(from, "h1"))
	if n := len(flaky()); n != 1 {
		t.Errorf("filed again at the same head: %d beads", n)
	}
	if !h.r.Log.Seen(from, events.ReadyToMerge, "h1") {
		t.Errorf("the action after the filing did not run")
	}
}
