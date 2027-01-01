package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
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
	"github.com/ericschaal/factory/internal/sh"
)

// headGitHub serves a fixed commit (or error) at main's head.
type headGitHub struct {
	GitHub
	mu   sync.Mutex
	head github.Commit
	err  error
}

func (g *headGitHub) Checks(context.Context, string) (*github.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return nil, g.err
	}
	c := g.head
	return &c, nil
}

// observeMain preserves recorded main health when checks cannot be read,
// updates it when they can, and forwards selected notices once via noticeOnce.
func TestObserveMainHealthAndNotices(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	redSHA := "0123456789abcdef0123456789abcdef01234567"
	stalledSHA := "fedcba9876543210fedcba9876543210fedcba98"

	gh := &headGitHub{head: github.Commit{
		Oid:         redSHA,
		CommittedAt: now.Add(-10 * time.Minute),
		Checks:      []github.Check{{Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}},
	}}
	r := testRepo(&Repo{Name: "demo", Path: dir, GH: gh, Log: events.Open(dir, "demo")}, defaultRepo())
	n := &fakeNotifier{}
	d := New(&config.Global{}, []*Repo{r}, nil, n, &bytes.Buffer{})
	d.SetNow(func() time.Time { return now })

	// 1. Red main: records health and sends one red notice with full SHA detail.
	d.observeMain(t.Context(), r)
	d.observeMain(t.Context(), r) // repeated read at same head is deduplicated
	if !d.mainRed["demo"] || !slices.Equal(d.mainFailed["demo"], []string{"test"}) {
		t.Fatalf("after red: mainRed=%v mainFailed=%v, want true [test]", d.mainRed["demo"], d.mainFailed["demo"])
	}
	if got := len(n.messages()); got != 1 {
		t.Fatalf("after red: got %d notices, want 1", got)
	}
	if !r.Log.Seen("", events.MainRed, redSHA) {
		t.Errorf("missing %s event for full SHA %s", events.MainRed, redSHA)
	}

	// 2. Unreadable main: preserves previously recorded health and sends unreadable notice once per day.
	gh.mu.Lock()
	gh.err = errors.New("HTTP 403:\n\tforbidden")
	gh.mu.Unlock()
	ci, age := d.observeMain(t.Context(), r)
	d.observeMain(t.Context(), r)
	if ci.State != "" || age != 0 {
		t.Errorf("after unreadable: ci=%+v age=%v, want empty and 0", ci, age)
	}
	if !d.mainRed["demo"] || !slices.Equal(d.mainFailed["demo"], []string{"test"}) {
		t.Fatalf("after unreadable: health changed to mainRed=%v mainFailed=%v, want preserved true [test]", d.mainRed["demo"], d.mainFailed["demo"])
	}
	if got := len(n.messages()); got != 2 {
		t.Fatalf("after unreadable: got %d notices, want 2", got)
	}
	if !r.Log.Seen("", events.MainUnreadable, "HTTP 403: forbidden (2026-12-04)") {
		t.Errorf("missing %s event with formatted error and calendar day", events.MainUnreadable)
	}

	// 3. Stalled main (with one failed check still accompanied by a pending check):
	// mainRed becomes false while mainFailed keeps the failed check; once age > MainRunLimit,
	// sends one stalled notice.
	gh.mu.Lock()
	gh.err = nil
	gh.head = github.Commit{
		Oid:         stalledSHA,
		CommittedAt: now,
		Checks: []github.Check{
			{Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE"},
			{Name: "e2e", Status: "IN_PROGRESS"},
		},
	}
	gh.mu.Unlock()
	d.observeMain(t.Context(), r) // first seen at now -> age 0, no stalled notice yet
	if d.mainRed["demo"] || !slices.Equal(d.mainFailed["demo"], []string{"lint"}) {
		t.Fatalf("while pending: mainRed=%v mainFailed=%v, want false [lint]", d.mainRed["demo"], d.mainFailed["demo"])
	}
	if got := len(n.messages()); got != 2 {
		t.Fatalf("inside run limit: got %d notices, want 2", got)
	}
	d.SetNow(func() time.Time { return now.Add(pipeline.MainRunLimit + 2*time.Minute) })
	d.observeMain(t.Context(), r)
	d.observeMain(t.Context(), r)
	if got := len(n.messages()); got != 3 {
		t.Fatalf("after stalled: got %d notices, want 3", got)
	}
	if !r.Log.Seen("", events.MainStalled, stalledSHA) {
		t.Errorf("missing %s event for full SHA %s", events.MainStalled, stalledSHA)
	}

	// 4. Healthy main: clears recorded health and sends no new notice.
	gh.mu.Lock()
	gh.head = github.Commit{
		Oid:         stalledSHA,
		CommittedAt: now,
		Checks:      []github.Check{{Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}
	gh.mu.Unlock()
	d.observeMain(t.Context(), r)
	if d.mainRed["demo"] || len(d.mainFailed["demo"]) != 0 {
		t.Fatalf("after healthy: mainRed=%v mainFailed=%v, want false empty", d.mainRed["demo"], d.mainFailed["demo"])
	}
	if got := len(n.messages()); got != 3 {
		t.Fatalf("after healthy: got %d notices, want 3", got)
	}
}

// mainChecks counts the head's age from when this process first saw it, not
// from an old commit date, and restarts it when the head changes, also when
// the tick and the lead read it at once.
func TestMainChecksAgeFromFirstSeen(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	gh := &headGitHub{head: github.Commit{Oid: "a", CommittedAt: now.Add(-3 * time.Hour)}}
	r := testRepo(&Repo{Name: "demo", GH: gh}, defaultRepo())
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

func corruptCommit(t *testing.T, dir, sha string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, ".git", "objects", sha[:2], sha[2:]), "corrupt")
}

func TestObserveCommitLookups(t *testing.T) {
	dir, _, head, gh := repoUpToDateWithMain(t, "t-1")
	missing := strings.Repeat("1", len(head))
	broken := strings.Repeat("2", len(head))
	corruptCommit(t, dir, broken)
	url := gh.url(1)
	for _, tc := range []struct {
		name, head, reviewed        string
		notFetched, gitError, valid bool
	}{
		{name: "approved", head: head, reviewed: head, valid: true},
		{name: "missing head", head: missing, reviewed: head, notFetched: true},
		{name: "corrupt head", head: broken, reviewed: head, gitError: true},
		{name: "missing review", head: head, reviewed: missing},
		{name: "corrupt review", head: head, reviewed: broken, gitError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := &github.PR{URL: url, State: github.PROpen, HeadRefOid: tc.head}
			r := testRepo(&Repo{
				Git: &gitx.Repo{Dir: dir},
				GH:  &digestPRGitHub{prs: map[string]*github.PR{url: pr}},
			}, defaultRepo())
			raw, err := json.Marshal(pipeline.State{
				V: pipeline.StateVersion, PR: url,
				Review: pipeline.Review{PR: url, Verdict: "merge", Head: tc.reviewed},
			})
			if err != nil {
				t.Fatal(err)
			}
			b := &beads.Bead{
				ID:       "t-1",
				Labels:   []string{beads.StageMerge},
				Metadata: map[string]json.RawMessage{beads.MetaKey: raw},
			}
			v, err := r.observe(t.Context(), b, true)
			switch {
			case tc.notFetched:
				if !errors.Is(err, pipeline.ErrHeadNotFetched) {
					t.Errorf("observe = %v, want ErrHeadNotFetched", err)
				}
			case tc.gitError:
				if sh.Code(err) != 128 || errors.Is(err, pipeline.ErrHeadNotFetched) {
					t.Errorf("observe = %v, want Git failure", err)
				}
			case err != nil:
				t.Fatal(err)
			case v.Approval.Reviewed != tc.reviewed || v.Approval.Valid != tc.valid:
				t.Errorf("approval = %+v, want valid %v for the reviewed head", v.Approval, tc.valid)
			}
		})
	}
}

// Repo.observe sets BaseAhead and HeadAt for a stage-ci or stage-review bead
// whose CI failed, and skips them when CI passed.
func TestObserveSetsBaseAheadOnFailedCI(t *testing.T) {
	dir, _, _, gh := repoBehindMain(t, "t-1")
	cfg := defaultRepo()
	r := testRepo(&Repo{Name: "demo", Path: dir, GH: gh, Git: &gitx.Repo{Dir: dir}, Log: events.Open(dir, "demo")}, cfg)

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
