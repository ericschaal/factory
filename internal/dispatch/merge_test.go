package dispatch

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// When GitHub accepts a merge and the follow-up PR read fails, the error is
// logged and the merge record says the merge could not be confirmed (without
// putting the read error in Refused). The bead stays open with the pending
// event logged, and a later tick closes it out once PR reads recover.
func TestMergeFollowUpPRReadFails(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Unconfirmed")
	v, err := h.r.observe(h.ctx, h.show(id), true)
	if err != nil || v.PR == nil {
		t.Fatalf("observe: %v, PR %v", err, v.PR)
	}
	head := v.PR.HeadRefOid
	method := h.gh.rules.MergeMethods[0]
	const readErr = "HTTP 502: bad gateway"

	h.gh.mu.Lock()
	h.gh.prErr, h.gh.prErrText = v.PR.URL, readErr
	h.gh.mu.Unlock()

	h.d.merge(h.ctx, h.r, v, pipeline.Merge{Method: method, Head: head}, events.MergePending)

	log := h.out.String()
	if !strings.Contains(log, readErr) {
		t.Errorf("log lacks read error %q:\n%s", readErr, log)
	}
	if !strings.Contains(log, "could not confirm") {
		t.Errorf("log does not say merge could not be confirmed:\n%s", log)
	}
	if strings.Contains(log, "not merged yet") {
		t.Errorf("log still claims PR is not merged yet:\n%s", log)
	}

	var tries []runrec.Doc
	for _, rec := range h.records(id) {
		if rec.Mode == runrec.ModeMergeTry {
			tries = append(tries, rec)
		}
	}
	if len(tries) != 1 {
		t.Fatalf("merge-try records = %+v, want 1", tries)
	}
	rec := tries[0]
	if rec.Head != head || rec.MergeTry == nil || rec.MergeTry.Method != method || rec.MergeTry.Refused != "" {
		t.Errorf("merge-try record = %+v (MergeTry=%+v), want head %s method %q refused \"\"", rec, rec.MergeTry, head, method)
	}
	if !strings.Contains(rec.Handoff, "could not confirm") || !strings.Contains(rec.Handoff, readErr) {
		t.Errorf("handoff = %q, want it to say merge could not be confirmed with %q", rec.Handoff, readErr)
	}
	if strings.Contains(rec.Handoff, "not merged yet") {
		t.Errorf("handoff = %q, must not say PR is not merged yet", rec.Handoff)
	}
	comments, err := h.bd.Comments(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) == 0 {
		t.Fatalf("no bead comments recorded for %s", id)
	}
	lastComment := comments[len(comments)-1].Text
	if !strings.Contains(lastComment, "could not confirm") || !strings.Contains(lastComment, readErr) {
		t.Errorf("bead comment = %q, want it to say merge could not be confirmed with %q", lastComment, readErr)
	}
	if strings.Contains(lastComment, "still open") || strings.Contains(lastComment, "not merged yet") {
		t.Errorf("bead comment = %q, must not claim the PR is still open or not merged yet", lastComment)
	}

	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, func(e events.Event) bool {
		return e.Bead == id && e.Event == events.MergePending && e.Detail == head && e.Link == v.PR.URL
	}); n != 1 {
		t.Errorf("%d %s events at %s, want 1", n, events.MergePending, head)
	}
	if b := h.show(id); b.Status != beads.StatusOpen {
		t.Fatalf("bead status = %s, want %s", b.Status, beads.StatusOpen)
	}

	h.gh.mu.Lock()
	st := h.gh.find(v.PR.URL).state
	h.gh.prErr, h.gh.prErrText = "", ""
	h.gh.mu.Unlock()
	if st != github.PRMerged {
		t.Fatalf("PR state = %s, want %s", st, github.PRMerged)
	}

	h.tick()
	if b := h.show(id); b.Status != beads.StatusClosed {
		t.Fatalf("bead status after PR reads recovered = %s, want %s", b.Status, beads.StatusClosed)
	}
	evs, err = events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, func(e events.Event) bool { return e.Bead == id && e.Event == events.PRMerged }); n != 1 {
		t.Errorf("%d %s events, want 1", n, events.PRMerged)
	}
	if n := count(evs, func(e events.Event) bool { return e.Bead == id && e.Event == events.BeadClosed }); n != 1 {
		t.Errorf("%d %s events, want 1", n, events.BeadClosed)
	}
}

// When the follow-up PR read succeeds, an open PR keeps the existing log line
// and handoff, and a merged PR closes the bead out without a merge-try record.
func TestMergeFollowUpPRReadSucceeds(t *testing.T) {
	t.Run("PR still open", func(t *testing.T) {
		h := newHarness(t, 1, false)
		id := h.readyToMerge("StillOpen")
		v, err := h.r.observe(h.ctx, h.show(id), true)
		if err != nil || v.PR == nil {
			t.Fatalf("observe: %v, PR %v", err, v.PR)
		}
		head := v.PR.HeadRefOid
		method := h.gh.rules.MergeMethods[0]

		h.gh.mu.Lock()
		h.gh.queued = true
		h.gh.mu.Unlock()

		h.d.merge(h.ctx, h.r, v, pipeline.Merge{Method: method, Head: head}, events.MergePending)

		wantLog := "t " + id + ": GitHub accepted the merge but the PR is not merged yet; waiting for it\n"
		if log := h.out.String(); !strings.Contains(log, wantLog) {
			t.Errorf("log lacks %q:\n%s", wantLog, log)
		}
		var tries []runrec.Doc
		for _, rec := range h.records(id) {
			if rec.Mode == runrec.ModeMergeTry {
				tries = append(tries, rec)
			}
		}
		if len(tries) != 1 {
			t.Fatalf("merge-try records = %+v, want 1", tries)
		}
		rec := tries[0]
		wantHandoff := "GitHub accepted the merge at " + head + "; the PR is not merged yet"
		if rec.Handoff != wantHandoff {
			t.Errorf("handoff = %q, want %q", rec.Handoff, wantHandoff)
		}
		if rec.MergeTry == nil || rec.MergeTry.Method != method || rec.MergeTry.Refused != "" {
			t.Errorf("MergeTry = %+v, want method %q refused \"\"", rec.MergeTry, method)
		}
		if b := h.show(id); b.Status != beads.StatusOpen {
			t.Errorf("bead status = %s, want %s", b.Status, beads.StatusOpen)
		}
	})

	t.Run("PR merged", func(t *testing.T) {
		h := newHarness(t, 1, false)
		id := h.readyToMerge("Confirmed")
		v, err := h.r.observe(h.ctx, h.show(id), true)
		if err != nil || v.PR == nil {
			t.Fatalf("observe: %v, PR %v", err, v.PR)
		}
		head := v.PR.HeadRefOid
		method := h.gh.rules.MergeMethods[0]

		h.d.merge(h.ctx, h.r, v, pipeline.Merge{Method: method, Head: head}, events.MergePending)

		if b := h.show(id); b.Status != beads.StatusClosed {
			t.Fatalf("bead status = %s, want %s", b.Status, beads.StatusClosed)
		}
		if n := h.mergeTries(id); n != 0 {
			t.Errorf("merge-try records = %d, want 0", n)
		}
		evs, err := events.Read(events.Path(h.repo))
		if err != nil {
			t.Fatal(err)
		}
		if n := count(evs, func(e events.Event) bool { return e.Bead == id && e.Event == events.PRMerged }); n != 1 {
			t.Errorf("%d %s events, want 1", n, events.PRMerged)
		}
		if n := count(evs, func(e events.Event) bool { return e.Bead == id && e.Event == events.MergePending }); n != 0 {
			t.Errorf("%d %s events, want 0", n, events.MergePending)
		}
	})
}

type mergeSpy struct {
	GitHub
	calls []struct {
		pr     int
		method string
		head   string
	}
}

func (g *mergeSpy) Merge(ctx context.Context, n int, method, head string) error {
	g.calls = append(g.calls, struct {
		pr     int
		method string
		head   string
	}{n, method, head})
	return g.GitHub.Merge(ctx, n, method, head)
}

// enqueue forwards the Enqueue action's method and head to GitHub without
// consulting the repo's policy again, and logs events.MergeQueued.
func TestEnqueueForwardsActionMethodAndHead(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.readyToMerge("Queued")
	v, err := h.r.observe(h.ctx, h.show(id), true)
	if err != nil || v.PR == nil {
		t.Fatalf("observe: %v, PR %v", err, v.PR)
	}
	head := v.PR.HeadRefOid

	h.r.SetFacts(Facts{Branch: "main", Rules: github.Rules{MergeMethods: []string{"rebase"}, MergeQueue: true}})
	h.gh.mu.Lock()
	h.gh.rules.MergeMethods = []string{"squash"}
	h.gh.queued = true
	h.gh.mu.Unlock()

	spy := &mergeSpy{GitHub: h.gh}
	h.r.GH = spy

	h.d.enqueue(h.ctx, h.r, v, pipeline.Enqueue{Method: "squash", Head: head})

	if len(spy.calls) != 1 || spy.calls[0].pr != v.PR.Number || spy.calls[0].method != "squash" || spy.calls[0].head != head {
		t.Fatalf("Merge calls = %+v, want [{pr:%d method:squash head:%s}]", spy.calls, v.PR.Number, head)
	}
	var tries []runrec.Doc
	for _, rec := range h.records(id) {
		if rec.Mode == runrec.ModeMergeTry {
			tries = append(tries, rec)
		}
	}
	if len(tries) != 1 || tries[0].Head != head || tries[0].MergeTry == nil || tries[0].MergeTry.Method != "squash" || tries[0].MergeTry.Refused != "" {
		t.Fatalf("merge-try records = %+v, want 1 squash at %s", tries, head)
	}
	evs, err := events.Read(events.Path(h.repo))
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, func(e events.Event) bool {
		return e.Bead == id && e.Event == events.MergeQueued && e.Detail == head && e.Link == v.PR.URL
	}); n != 1 {
		t.Errorf("%d %s events at %s, want 1", n, events.MergeQueued, head)
	}
}

// mergeCalls answers a merge with mergeErr and the PR read after it with pr
// and prErr, and lists the calls it got.
type mergeCalls struct {
	GitHub
	mergeErr, prErr error
	pr              *github.PR
	calls           []string
}

func (g *mergeCalls) Merge(context.Context, int, string, string) error {
	g.calls = append(g.calls, "merge")
	return g.mergeErr
}

func (g *mergeCalls) PR(context.Context, string) (*github.PR, error) {
	g.calls = append(g.calls, "read PR")
	return g.pr, g.prErr
}

func (g *mergeCalls) DefaultBranch(context.Context) (string, error) {
	g.calls = append(g.calls, "read rules")
	return "main", nil
}

func (g *mergeCalls) BranchRules(context.Context, string) (*github.Rules, error) {
	return &github.Rules{}, nil
}

// The PR is read back only after GitHub accepted the merge, and the branch
// rules only after it refused.
func TestMergeFollowUpCalls(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mergeErr, prErr error
		wantCalls       []string
		wantEvent       string // "" when nothing is recorded
		wantRefused     string
	}{
		{"no answer", errors.New("HTTP 502: bad gateway"), nil, []string{"merge"}, "", ""},
		{"refused", errors.New("merge method not allowed"), nil, []string{"merge", "read rules"}, events.MergeRefused, "merge method not allowed"},
		{"still open", nil, nil, []string{"merge", "read PR"}, events.MergePending, ""},
		{"read fails", nil, errors.New("HTTP 502: bad gateway"), []string{"merge", "read PR"}, events.MergePending, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := beads.Bead{ID: "t-merge", Status: beads.StatusOpen, Labels: []string{beads.StageMerge}}
			open := &github.PR{Number: 1, State: github.PROpen, HeadRefOid: "h1"}
			gh := &mergeCalls{mergeErr: tc.mergeErr, prErr: tc.prErr}
			if tc.prErr == nil {
				gh.pr = open
			}
			var recs []runrec.Doc
			r := testRepo(&Repo{
				Name: "demo", Path: t.TempDir(), BD: newMemBeadStore(b), GH: gh, Log: events.Open(t.TempDir(), "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) },
			}, nil)
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})

			d.merge(t.Context(), r, pipeline.View{Bead: &b, PR: open}, pipeline.Merge{Method: "squash", Head: "h1"}, events.MergePending)

			if !slices.Equal(gh.calls, tc.wantCalls) {
				t.Errorf("GitHub calls = %q, want %q", gh.calls, tc.wantCalls)
			}
			evs, err := r.Log.Read()
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantEvent == "" {
				if len(recs) != 0 || len(evs) != 0 {
					t.Errorf("records = %+v, events = %+v, want none", recs, evs)
				}
				return
			}
			if len(recs) != 1 || recs[0].MergeTry == nil || recs[0].MergeTry.Refused != tc.wantRefused {
				t.Errorf("records = %+v, want one merge try with refusal %q", recs, tc.wantRefused)
			}
			if n := count(evs, func(e events.Event) bool { return e.Event == tc.wantEvent && e.Detail == "h1" }); n != 1 || len(evs) != 1 {
				t.Errorf("events = %+v, want one %s at h1", evs, tc.wantEvent)
			}
		})
	}
}
