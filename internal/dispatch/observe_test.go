package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
)

// headGitHub serves a fixed commit at main's head.
type headGitHub struct {
	GitHub
	mu   sync.Mutex
	head github.Commit
}

func (g *headGitHub) Checks(context.Context, string) (*github.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.head
	return &c, nil
}

// mainChecks counts the head's age from when this process first saw it, not
// from an old commit date, and restarts it when the head changes, also when
// the tick and the lead read it at once.
func TestMainChecksAgeFromFirstSeen(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	gh := &headGitHub{head: github.Commit{Oid: "a", CommittedAt: now.Add(-3 * time.Hour)}}
	r := &Repo{Name: "demo", Cfg: config.DefaultRepo(), GH: gh}
	age := func(at time.Time) time.Duration {
		t.Helper()
		_, _, a, err := r.mainChecks(context.Background(), at)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { age(now) })
	}
	wg.Wait()
	if a := age(now); a != 0 {
		t.Errorf("old commit seen just now: age %v, want 0", a)
	}
	if a := age(now.Add(40 * time.Minute)); a != 40*time.Minute {
		t.Errorf("same head 40m later: age %v, want 40m", a)
	}
	gh.mu.Lock()
	gh.head = github.Commit{Oid: "b", CommittedAt: now.Add(-2 * time.Hour)}
	gh.mu.Unlock()
	if a := age(now.Add(time.Hour)); a != 0 {
		t.Errorf("new head: age %v, want 0", a)
	}
}

// Repo.observe sets BaseAhead and HeadAt for a stage-ci or stage-review bead
// whose CI failed, and skips them when CI passed.
func TestObserveSetsBaseAheadOnFailedCI(t *testing.T) {
	dir, _, _, gh := repoBehindMain(t, "t-1")
	cfg := config.DefaultRepo()
	r := &Repo{Name: "demo", Path: dir, Cfg: cfg, GH: gh, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}

	for _, c := range []struct {
		name      string
		stage     string
		ciState   string
		wantAhead bool
		wantTime  bool
	}{
		{"stage ci, CI fail", beads.StageCI, "fail", true, true},
		{"stage review, CI fail", beads.StageReview, "fail", true, true},
		{"stage ci, CI pass", beads.StageCI, "pass", false, false},
		{"stage review, CI pass", beads.StageReview, "pass", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			gh.mu.Lock()
			gh.ci = func(string, int) string { return c.ciState }
			gh.mu.Unlock()
			b := &beads.Bead{ID: "t-1", Title: "Red PR", Status: "open", Labels: []string{c.stage}}
			v, err := r.observe(context.Background(), b, true)
			if err != nil {
				t.Fatal(err)
			}
			if v.BaseAhead != c.wantAhead {
				t.Errorf("BaseAhead = %v, want %v", v.BaseAhead, c.wantAhead)
			}
			if gotTime := !v.HeadAt.IsZero(); gotTime != c.wantTime {
				t.Errorf("HeadAt set = %v (%v), want %v", gotTime, v.HeadAt, c.wantTime)
			}
		})
	}

	t.Run("stage ci, CI fail, up to date", func(t *testing.T) {
		if err := gh.UpdateBranch(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		run(t, dir, "git", "fetch", "-q", "origin")
		gh.mu.Lock()
		gh.ci = func(string, int) string { return "fail" }
		gh.mu.Unlock()
		b := &beads.Bead{ID: "t-1", Title: "Red PR", Status: "open", Labels: []string{beads.StageCI}}
		v, err := r.observe(context.Background(), b, true)
		if err != nil {
			t.Fatal(err)
		}
		if v.BaseAhead {
			t.Errorf("BaseAhead = true after update, want false")
		}
		if v.HeadAt.IsZero() {
			t.Errorf("HeadAt is zero, want commit time")
		}
	})
}

// logGitHub serves a failed job's log and counts the reads, failing them
// while fail is set.
type logGitHub struct {
	GitHub
	reads []int64
	fail  bool
}

func (g *logGitHub) FailedLog(_ context.Context, runID int64, _ int) (string, error) {
	g.reads = append(g.reads, runID)
	if g.fail {
		return "", errors.New("gh: HTTP 502")
	}
	return pipeline.LimitLine(time.Date(2026, 12, 9, 18, 30, 0, 0, time.UTC)), nil
}

// CI triage reads the failed jobs' logs once per failed head and job links,
// only where it triages. A read that fails is an error, so the bead is not
// triaged without its log, and the logs are read again next tick.
func TestCILogsOncePerFailedHead(t *testing.T) {
	gh := &logGitHub{}
	r := &Repo{Name: "demo", GH: gh}
	job := func(run, job int) github.Check {
		return github.Check{Typename: "CheckRun", Name: "evals", Status: "COMPLETED", Conclusion: "FAILURE",
			DetailsURL: fmt.Sprintf("https://github.com/o/r/actions/runs/%d/job/%d", run, job)}
	}
	view := func(stage, head string, checks ...github.Check) pipeline.View {
		return pipeline.View{Bead: &beads.Bead{ID: "t-1", Labels: []string{stage}},
			PR: &github.PR{State: github.PROpen, HeadRefOid: head}, CI: github.CI{State: github.CIFail, Failed: checks}}
	}
	cancelled := job(9, 1)
	cancelled.Conclusion = "CANCELLED"
	for _, c := range []struct {
		name  string
		v     pipeline.View
		fail  bool
		reads []int64
	}{
		{"first failed head: read", view(beads.StageCI, "h1", job(7, 1), job(7, 2), cancelled), false, []int64{7}},
		{"same head, next tick: no read", view(beads.StageCI, "h1", job(7, 1), job(7, 2), cancelled), false, nil},
		{"same head at review: no read", view(beads.StageReview, "h1", job(7, 1), job(7, 2), cancelled), false, nil},
		{"rerun failed again, new job links: read", view(beads.StageCI, "h1", job(7, 3)), false, []int64{7}},
		{"new head: read", view(beads.StageMerge, "h2", job(8, 1)), false, []int64{8}},
		{"stage changes: no read", view(beads.StageChanges, "h3", job(10, 1)), false, nil},
		{"read fails: error", view(beads.StageCI, "h4", job(11, 1)), true, []int64{11}},
		{"after a failed read: read again", view(beads.StageCI, "h4", job(11, 1)), false, []int64{11}},
	} {
		t.Run(c.name, func(t *testing.T) {
			gh.reads, gh.fail = nil, c.fail
			logs, err := r.ciLogs(context.Background(), c.v)
			if (err != nil) != c.fail {
				t.Errorf("err = %v, want an error: %v", err, c.fail)
			}
			if !slices.Equal(gh.reads, c.reads) {
				t.Errorf("read runs %v, want %v", gh.reads, c.reads)
			}
			stage := c.v.Bead.Stage()
			if want := !c.fail && stage != beads.StageChanges; want != strings.HasPrefix(logs[c.v.CI.Failed[0].RunID()], pipeline.LimitMarker) {
				t.Errorf("logs %v, want the limit line: %v", logs, want)
			}
		})
	}
}

// A failed log read fails the observation, so the tick does not triage the
// bead without its log: no move to the author on a gh error.
func TestObserveFailsWithoutCILog(t *testing.T) {
	dir, _, _, gh := repoBehindMain(t, "t-1")
	gh.mu.Lock()
	gh.ci = func(string, int) string { return "fail" }
	gh.mu.Unlock()
	lg := &failLogGitHub{fakeGitHub: gh}
	var out strings.Builder
	d := &Dispatcher{Out: &out}
	r := &Repo{Name: "demo", Path: dir, Cfg: config.DefaultRepo(), GH: lg, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}
	b := &beads.Bead{ID: "t-1", Title: "Red PR", Status: "open", Labels: []string{beads.StageCI}}
	if _, err := d.observe(context.Background(), r, b, true); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("observe err = %v, want the failed log read", err)
	}
	lg.ok = true
	v, err := d.observe(context.Background(), r, b, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.CILogs) != 1 {
		t.Errorf("CILogs = %v, want the run's log once it reads", v.CILogs)
	}
}

// failLogGitHub is fakeGitHub whose failed-job logs cannot be read until ok.
type failLogGitHub struct {
	*fakeGitHub
	ok bool
}

func (g *failLogGitHub) FailedLog(ctx context.Context, runID int64, lines int) (string, error) {
	if !g.ok {
		return "", errors.New("gh: HTTP 502")
	}
	return g.fakeGitHub.FailedLog(ctx, runID, lines)
}
