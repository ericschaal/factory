package dispatch

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// The merge line's own UpdateBranch keeps its existing pr.updated event detail.
func TestMergeLineUpdateBranchDetailUnchanged(t *testing.T) {
	dir, _, prHead, gh := repoBehindMain(t, "t-1")
	gh.ci = func(string, int) string { return "pass" }
	cfg := defaultRepo()
	r := testRepo(&Repo{Name: "demo", Path: dir, GH: gh, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}, cfg)
	d := New(&config.Global{Cap: 1, RepoCap: 1, AutoMerge: true}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	d.SetNow(func() time.Time { return now })

	b := &beads.Bead{ID: "t-1", Title: "Approved PR", Status: "open", Labels: []string{beads.StageMerge}}
	v, err := r.observe(context.Background(), b, true)
	if err != nil {
		t.Fatal(err)
	}
	v.Approval = pipeline.Approval{Reviewed: prHead, Since: now, Valid: true}
	v.Main = github.CI{State: github.CIPass}

	a := pipeline.MergeLine([]pipeline.View{v}, nil, d.policy(r), now)["t-1"]
	u, ok := a.(pipeline.UpdateBranch)
	if !ok || u.Reason != "" {
		t.Fatalf("MergeLine action = %#v, want UpdateBranch with empty Reason", a)
	}
	d.act(context.Background(), r, v, a)

	evs, err := events.Read(events.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	const wantDetail = "merged main into the branch; CI reruns, review holds"
	if len(evs) != 1 || evs[0].Event != events.PRUpdated || evs[0].Detail != wantDetail {
		t.Fatalf("events = %+v, want one %s with %q", evs, events.PRUpdated, wantDetail)
	}
}

func TestOwnRecord(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	d := New(&config.Global{}, nil, nil, nil, nil)
	d.SetNow(func() time.Time { return now })

	w := d.ownRecord(runrec.ModeRerun, beads.StageCI)
	wantPrefix := runrec.RunPrefix + "dispatch-20261207T123000Z-"
	if !strings.HasPrefix(w.Run, wantPrefix) {
		t.Errorf("Run = %q, want prefix %q", w.Run, wantPrefix)
	}
	if w.Mode != runrec.ModeRerun || w.Outcome != beads.StageCI {
		t.Errorf("Mode, Outcome = %q, %q; want %q, %q", w.Mode, w.Outcome, runrec.ModeRerun, beads.StageCI)
	}
	if !w.Started.Equal(now) || !w.Ended.Equal(now) {
		t.Errorf("Started, Ended = %v, %v; want %v", w.Started, w.Ended, now)
	}
}
