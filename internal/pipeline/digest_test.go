package pipeline

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

var digestNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func TestDigestDue(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		in            DigestNow
		wantScheduled bool
		wantDue       bool
	}{
		{"scheduling disabled", DigestNow{Enabled: false, At: at, Now: at}, false, false},
		{"scheduling disabled with zero time", DigestNow{Enabled: false, Now: at}, false, false},
		{"enabled with zero scheduled time", DigestNow{Enabled: true, Now: at}, false, false},
		{"before scheduled time", DigestNow{Enabled: true, At: at, Now: at.Add(-time.Second)}, false, false},
		{"first attempt at scheduled time", DigestNow{Enabled: true, At: at, Now: at}, true, true},
		{"first attempt after scheduled time", DigestNow{Enabled: true, At: at, Now: at.Add(time.Minute)}, true, true},
		{"today's file exists", DigestNow{Enabled: true, At: at, Exists: true, Now: at}, true, false},
		{"last attempt less than one hour ago", DigestNow{Enabled: true, At: at, Last: at, Now: at.Add(time.Hour - time.Second)}, true, false},
		{"retry exactly one hour after last attempt", DigestNow{Enabled: true, At: at, Last: at, Now: at.Add(time.Hour)}, true, true},
		{"retry after one hour when today's file exists", DigestNow{Enabled: true, At: at, Exists: true, Last: at, Now: at.Add(time.Hour)}, true, false},
		{"retry before scheduled time", DigestNow{Enabled: true, At: at, Last: at.Add(-2 * time.Hour), Now: at.Add(-time.Second)}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.in.Scheduled(); got != tc.wantScheduled {
				t.Errorf("Scheduled() = %v, want %v", got, tc.wantScheduled)
			}
			if got := DigestDue(tc.in); got != tc.wantDue {
				t.Errorf("DigestDue() = %v, want %v", got, tc.wantDue)
			}
		})
	}
}

// digestState is the state a needs-human implement record left ago, with
// the question q ("" for none).
func digestState(ago time.Duration, q string) State {
	lines := []string{"run: r", "skill: implement-bead", "mode: new", "outcome: needs-human"}
	if q != "" {
		lines = append(lines, "question: "+q)
	}
	return st(rec(digestNow.Add(-ago), lines...))
}

func TestBuildDigest(t *testing.T) {
	ci := func(names ...string) *ghtype.PR {
		pr := &ghtype.PR{}
		for _, n := range names {
			pr.Checks = append(pr.Checks, ghtype.Check{Name: n, Status: "COMPLETED", Conclusion: "SUCCESS"})
		}
		return pr
	}
	mk := func(id, stage string, status string, extra ...string) beadtype.Bead {
		return beadtype.Bead{ID: id, Title: id, Status: status, Labels: append([]string{stage}, extra...), CreatedAt: digestNow.Add(-1000 * time.Hour)}
	}
	open := []DigestBead{
		{Bead: mk("old", "stage:review", "blocked", beadtype.NeedsHuman), State: digestState(100*time.Hour, "which?")},
		{Bead: mk("older", "stage:ci", "blocked", beadtype.NeedsHuman), State: digestState(200*time.Hour, "")},
		{Bead: mk("ci", "stage:ci", "open"), State: digestState(30*time.Hour, ""), PR: ci("build"), Required: []string{"build", "lint"}},
		{Bead: mk("fresh", "stage:review", "open"), State: digestState(2*time.Hour, "")},
		{Bead: mk("running", "stage:changes", "in_progress"), State: digestState(40*time.Hour, "")},
		{Bead: mk("queued", "stage:implement", "open", beadtype.TierAdvanced), State: State{}},
		{Bead: mk("unstaged", "area:x", "open"), State: digestState(90*time.Hour, "")},
		{Bead: mk("rev", "stage:review", "open"), State: digestState(25*time.Hour, "")},
		{Bead: mk("adopted", "stage:ci", "open"), State: State{}},
	}
	today := digestNow.Local()
	yesterday := today.Add(-24 * time.Hour)
	evs := []events.Event{
		{Time: today, Event: events.BeadClosed}, {Time: today, Event: events.RunStarted},
		{Time: today, Event: events.RunStarted}, {Time: today, Event: events.Escalated}, {Time: today, Event: events.HandedUp},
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
	want := "adopted: at CI with no PR found,ci: required checks never reported: lint,rev: waiting for a review"
	if got := strings.Join(s, ","); got != want {
		t.Errorf("stuck = %s", got)
	}
	if d.Closed != 1 || d.Runs != 2 || d.Escalations != 1 || d.HandUps != 1 || d.Advanced != 1 {
		t.Errorf("counts = %d %d %d %d %d", d.Closed, d.Runs, d.Escalations, d.HandUps, d.Advanced)
	}
	md := d.Markdown("## Shipped\nPR #1\n## In flight\nx", digestNow)
	for _, sub := range []string{"waiting 8d 8h", "which?", "- Runs: 2", "advanced models: 1 (open beads on them: 1)", "## Shipped\nPR #1", "## In flight\nx"} {
		if !strings.Contains(md, sub) {
			t.Errorf("markdown lacks %q:\n%s", sub, md)
		}
	}

	// A staged bead the lead set aside, or that waits on something else, is
	// not stuck however stale its record; with needs-human it still waits.
	for _, tc := range []struct {
		name           string
		bead           beadtype.Bead
		waiting, stuck bool
	}{
		{"stale deferred", mk("x", "stage:review", "deferred"), false, false},
		{"stale blocked without needs-human", mk("x", "stage:ci", "blocked"), false, false},
		{"stale deferred with needs-human", mk("x", "stage:review", "deferred", beadtype.NeedsHuman), true, false},
		{"stale blocked with needs-human", mk("x", "stage:ci", "blocked", beadtype.NeedsHuman), true, false},
		{"stale open", mk("x", "stage:review", "open"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := BuildDigest([]DigestBead{{Bead: tc.bead, State: digestState(100*time.Hour, "")}}, nil, today, digestNow)
			if got := len(d.Waiting) == 1; got != tc.waiting {
				t.Errorf("waiting = %v, want %v", d.Waiting, tc.waiting)
			}
			if got := len(d.Stuck) == 1; got != tc.stuck {
				t.Errorf("stuck = %v, want %v", d.Stuck, tc.stuck)
			}
		})
	}
}

func TestDigestCannotReproduce(t *testing.T) {
	today := digestNow.Local()
	closed := func(at time.Time, id, detail string) events.Event {
		return events.Event{Time: at, Event: events.BeadClosed, Bead: id, Title: "Title " + id, Detail: detail}
	}
	for _, tc := range []struct {
		name string
		evs  []events.Event
		want []ClosedBead
		line string // the Numbers line, "" for none
	}{
		{"none", nil, nil, ""},
		{"other closes", []events.Event{closed(today, "a-1", ClosedAlreadyDone), closed(today, "a-2", "")}, nil, ""},
		{"one", []events.Event{closed(today, "a-1", ClosedCannotReproduce)},
			[]ClosedBead{{"a-1", "Title a-1"}}, `- Closed as cannot reproduce: 1 (a-1 "Title a-1")`},
		{"two among others", []events.Event{
			closed(today, "a-1", ClosedCannotReproduce), closed(today, "a-2", ClosedAlreadyDone), closed(today, "a-3", ClosedCannotReproduce),
		}, []ClosedBead{{"a-1", "Title a-1"}, {"a-3", "Title a-3"}}, `- Closed as cannot reproduce: 2 (a-1 "Title a-1", a-3 "Title a-3")`},
		{"another day", []events.Event{closed(today.Add(-24*time.Hour), "a-1", ClosedCannotReproduce)}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := BuildDigest(nil, tc.evs, today, digestNow)
			if !reflect.DeepEqual(d.CannotReproduce, tc.want) {
				t.Errorf("CannotReproduce = %v, want %v", d.CannotReproduce, tc.want)
			}
			numbers := d.NumbersMarkdown()
			if got := strings.Contains(numbers, "cannot reproduce"); got != (tc.line != "") {
				t.Errorf("Numbers names cannot reproduce = %v, want %v:\n%s", got, tc.line != "", numbers)
			}
			if !strings.Contains(numbers, tc.line) {
				t.Errorf("Numbers lacks %q:\n%s", tc.line, numbers)
			}
		})
	}
}

func TestDigestEscapes(t *testing.T) {
	today := digestNow.Local()
	escaped := func(at time.Time, id, pr string) events.Event {
		e := EscapeEvent(id, "Title "+id, Merged{Commit: "abcdef1", PR: pr})
		e.Time = at
		return e
	}
	for _, tc := range []struct {
		name  string
		evs   []events.Event
		want  []Escape
		lines string
	}{
		{"none", []events.Event{{Time: today, Event: events.BeadFiled, Bead: "a-1"}}, nil, "- Bugs traced to merged PRs: 0\n- Runs"},
		{"two", []events.Event{escaped(today, "a-1", "pr/1"), escaped(today, "a-2", "pr/2")},
			[]Escape{{"a-1", "Title a-1", "pr/1"}, {"a-2", "Title a-2", "pr/2"}},
			"- Bugs traced to merged PRs: 2\n  - a-1 \"Title a-1\", from pr/1\n  - a-2 \"Title a-2\", from pr/2\n- Runs"},
		{"another day", []events.Event{escaped(today.Add(-24*time.Hour), "a-1", "pr/1")}, nil, "- Bugs traced to merged PRs: 0\n- Runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := BuildDigest(nil, tc.evs, today, digestNow)
			if !reflect.DeepEqual(d.Escapes, tc.want) {
				t.Errorf("Escapes = %v, want %v", d.Escapes, tc.want)
			}
			if numbers := d.NumbersMarkdown(); !strings.Contains(numbers, tc.lines) {
				t.Errorf("Numbers lacks %q:\n%s", tc.lines, numbers)
			}
		})
	}
}

func TestDigestEmpty(t *testing.T) {
	md := BuildDigest(nil, nil, digestNow, digestNow).Markdown("", digestNow)
	if strings.Count(md, "None.") != 4 {
		t.Errorf("want None. in four sections:\n%s", md)
	}
}

func TestStuckReasonCI(t *testing.T) {
	check := func(name, status, conclusion string) ghtype.Check {
		return ghtype.Check{Typename: "CheckRun", Name: name, Status: status, Conclusion: conclusion}
	}
	pass := func(name string) ghtype.Check { return check(name, "COMPLETED", "SUCCESS") }
	fail := func(name string) ghtype.Check { return check(name, "COMPLETED", "FAILURE") }
	running := func(name string) ghtype.Check { return check(name, "IN_PROGRESS", "") }
	pr := func(checks ...ghtype.Check) *ghtype.PR { return &ghtype.PR{Checks: checks} }

	bead := beadtype.Bead{ID: "x", Labels: []string{beadtype.StageCI}, Status: "open"}
	for _, tc := range []struct {
		name  string
		pr    *ghtype.PR
		prErr string
		req   []string
		want  string
	}{
		{"PR error", nil, "gh: timeout", nil, "could not read the PR: gh: timeout"},
		{"no PR", nil, "", nil, "at CI with no PR found"},
		{"missing", pr(pass("build")), "", []string{"build", "lint"}, "required checks never reported: lint"},
		{"missing takes precedence", pr(fail("build"), running("e2e")), "", []string{"build", "e2e", "lint"}, "required checks never reported: lint"},
		{"failed", pr(pass("lint"), fail("build")), "", []string{"lint", "build"}, "checks failed: build"},
		{"multiple failed", pr(fail("build"), fail("lint")), "", []string{"build", "lint"}, "checks failed: build, lint"},
		{"pending", pr(pass("lint"), running("build")), "", []string{"lint", "build"}, "checks still running: build"},
		{"failed and pending", pr(fail("build"), running("e2e")), "", []string{"build", "e2e"}, "checks failed: build; checks still running: e2e"},
		{"status context failed", pr(ghtype.Check{Typename: "StatusContext", Context: "ci/legacy", State: "FAILURE"}), "", nil, "checks failed: ci/legacy"},
		{"no checks reported", &ghtype.PR{}, "", nil, "CI has not finished"},
		{"all passing fallback", pr(pass("build")), "", []string{"build"}, "CI has not finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := stuckReason(DigestBead{Bead: bead, PR: tc.pr, PRErr: tc.prErr, Required: tc.req})
			if got != tc.want {
				t.Errorf("stuckReason = %q, want %q", got, tc.want)
			}
		})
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
		t.Run(tc.name, func(t *testing.T) {
			if md := (Digest{}).Markdown(tc.prose, digestNow); !strings.Contains(md, tc.want) {
				t.Errorf("lacks %q:\n%s", tc.want, md)
			}
		})
	}
	if md := (Digest{}).Markdown("# Shipped today\nA\n# in flight now\nB", digestNow); !strings.Contains(md, "## In flight\nB") {
		t.Errorf("in flight lost:\n%s", md)
	}
	b := beadtype.Bead{ID: "x", Labels: []string{"stage:ci"}, Status: "open"}
	d := BuildDigest([]DigestBead{{Bead: b, State: digestState(30*time.Hour, ""), PRErr: "gh: timeout"}}, nil, digestNow, digestNow)
	if len(d.Stuck) != 1 || d.Stuck[0].Reason != "could not read the PR: gh: timeout" {
		t.Errorf("stuck = %+v", d.Stuck)
	}
}

func TestBuildDigestUnreadableState(t *testing.T) {
	t.Parallel()
	today := digestNow.Local()
	const stateErr = "x-1: metadata factory: unreadable state: version 99, this dispatcher reads 1"

	t.Run("needs-human waits from creation with diagnostic", func(t *testing.T) {
		t.Parallel()
		created := digestNow.Add(-50 * time.Hour)
		b := beadtype.Bead{
			ID:        "w-bad",
			Title:     "Choose rollout",
			Status:    beadtype.StatusBlocked,
			Labels:    []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.TierAdvanced},
			CreatedAt: created,
		}
		// Even if State carries stale values, StateErr takes precedence and uses CreatedAt.
		d := BuildDigest([]DigestBead{{
			Bead:     b,
			State:    digestState(5*time.Hour, "ignored question"),
			StateErr: "x-1: metadata factory:\nunreadable state: bad json",
		}}, nil, today, digestNow)
		if len(d.Waiting) != 1 {
			t.Fatalf("Waiting = %+v, want 1 entry", d.Waiting)
		}
		if len(d.Stuck) != 0 {
			t.Errorf("Stuck = %+v, want empty", d.Stuck)
		}
		w := d.Waiting[0]
		if w.ID != "w-bad" || w.Title != "Choose rollout" || w.Stage != beadtype.StageReview {
			t.Errorf("Waiting metadata = %+v", w)
		}
		if !w.Since.Equal(created) {
			t.Errorf("Waiting.Since = %v, want creation time %v", w.Since, created)
		}
		wantQ := "could not read the state: x-1: metadata factory: unreadable state: bad json"
		if w.Question != wantQ {
			t.Errorf("Waiting.Question = %q, want %q", w.Question, wantQ)
		}
		if d.Advanced != 1 {
			t.Errorf("Advanced = %d, want 1", d.Advanced)
		}
	})

	t.Run("stuck eligibility follows creation-time fallback", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			stage     string
			status    string
			age       time.Duration
			extra     []string
			wantStuck bool
			wantAdv   int
		}{
			{"ci old enough", beadtype.StageCI, beadtype.StatusOpen, 30 * time.Hour, []string{beadtype.TierAdvanced}, true, 1},
			{"review old enough", beadtype.StageReview, beadtype.StatusOpen, 25 * time.Hour, nil, true, 0},
			{"merge old enough", beadtype.StageMerge, beadtype.StatusOpen, 48 * time.Hour, nil, true, 0},
			{"ci at boundary", beadtype.StageCI, beadtype.StatusOpen, DigestStuckAfter, nil, false, 0},
			{"ci fresh", beadtype.StageCI, beadtype.StatusOpen, 2 * time.Hour, []string{beadtype.TierAdvanced}, false, 1},
			{"implement old", beadtype.StageImplement, beadtype.StatusOpen, 100 * time.Hour, []string{beadtype.TierAdvanced}, false, 1},
			{"changes old", beadtype.StageChanges, beadtype.StatusOpen, 100 * time.Hour, nil, false, 0},
			{"unstaged old", "", beadtype.StatusOpen, 100 * time.Hour, nil, false, 0},
			{"blocked ci without needs-human", beadtype.StageCI, beadtype.StatusBlocked, 100 * time.Hour, nil, false, 0},
			{"in_progress ci", beadtype.StageCI, beadtype.StatusInProgress, 100 * time.Hour, nil, false, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				created := digestNow.Add(-tc.age)
				var labels []string
				if tc.stage != "" {
					labels = append(labels, tc.stage)
				}
				labels = append(labels, tc.extra...)
				b := beadtype.Bead{
					ID:        "b-1",
					Title:     "Bead",
					Status:    tc.status,
					Labels:    labels,
					CreatedAt: created,
				}
				d := BuildDigest([]DigestBead{{
					Bead:     b,
					State:    digestState(100*time.Hour, ""),
					StateErr: stateErr,
				}}, nil, today, digestNow)
				if len(d.Waiting) != 0 {
					t.Errorf("Waiting = %+v, want empty", d.Waiting)
				}
				if got := len(d.Stuck) == 1; got != tc.wantStuck {
					t.Fatalf("Stuck = %+v, want stuck=%v", d.Stuck, tc.wantStuck)
				}
				if tc.wantStuck {
					s := d.Stuck[0]
					if !s.Since.Equal(created) {
						t.Errorf("Stuck.Since = %v, want creation time %v", s.Since, created)
					}
					wantReason := "could not read the state: " + stateErr
					if s.Reason != wantReason {
						t.Errorf("Stuck.Reason = %q, want %q", s.Reason, wantReason)
					}
				}
				if d.Advanced != tc.wantAdv {
					t.Errorf("Advanced = %d, want %d", d.Advanced, tc.wantAdv)
				}
			})
		}
	})
}

func TestDigestStuck(t *testing.T) {
	mk := func(status string, labels ...string) beadtype.Bead {
		return beadtype.Bead{ID: "x", Title: "x", Status: status, Labels: labels, CreatedAt: digestNow.Add(-1000 * time.Hour)}
	}
	fresh := func(labels ...string) beadtype.Bead {
		b := mk("open", labels...)
		b.CreatedAt = digestNow.Add(-2 * time.Hour)
		return b
	}
	for _, tc := range []struct {
		name  string
		bead  beadtype.Bead
		state State
		want  bool
	}{
		{"stuck at stage:ci past DigestStuckAfter", mk("open", beadtype.StageCI), digestState(30*time.Hour, ""), true},
		{"stuck at stage:review past DigestStuckAfter", mk("open", beadtype.StageReview), digestState(25*time.Hour, ""), true},
		{"at DigestStuckAfter boundary", mk("open", beadtype.StageCI), digestState(DigestStuckAfter, ""), false},
		{"fresh under DigestStuckAfter", mk("open", beadtype.StageCI), digestState(2*time.Hour, ""), false},
		{"no run record at stage:ci", mk("open", beadtype.StageCI), State{}, true},
		{"no run record at stage:review", mk("open", beadtype.StageReview), State{}, true},
		{"no run record at stage:merge", mk("open", beadtype.StageMerge), State{}, true},
		{"no run record, created under DigestStuckAfter", fresh(beadtype.StageCI), State{}, false},
		{"no run record, needs-human", mk("open", beadtype.StageCI, beadtype.NeedsHuman), State{}, false},
		{"no run record, unstaged", mk("open", "area:x"), State{}, false},
		{"no run record at stage:implement", mk("open", beadtype.StageImplement), State{}, false},
		{"no run record at stage:changes", mk("open", beadtype.StageChanges), State{}, false},
		{"stale record at stage:implement", mk("open", beadtype.StageImplement), digestState(30*time.Hour, ""), true},
		{"needs-human", mk("open", beadtype.StageCI, beadtype.NeedsHuman), digestState(30*time.Hour, ""), false},
		{"in_progress", mk("in_progress", beadtype.StageCI), digestState(30*time.Hour, ""), false},
		{"blocked", mk("blocked", beadtype.StageCI), digestState(30*time.Hour, ""), false},
		{"deferred", mk("deferred", beadtype.StageCI), digestState(30*time.Hour, ""), false},
		{"closed", mk("closed", beadtype.StageCI), digestState(30*time.Hour, ""), false},
		{"unstaged", mk("open", "area:x"), digestState(30*time.Hour, ""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DigestStuck(tc.bead, tc.state, digestNow); got != tc.want {
				t.Errorf("DigestStuck = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnplanned(t *testing.T) {
	for _, c := range []struct {
		name   string
		bead   beadtype.Bead
		counts bool
	}{
		{"open stage-less", beadtype.Bead{Status: "open", Type: "task"}, true},
		{"in_progress stage-less", beadtype.Bead{Status: "in_progress", Type: "task"}, false},
		{"blocked stage-less without needs-human", beadtype.Bead{Status: "blocked", Type: "bug"}, false},
		{"needs-human", beadtype.Bead{Status: "open", Type: "task", Labels: []string{beadtype.NeedsHuman}}, false},
		{"epic", beadtype.Bead{Status: "open", Type: "epic"}, false},
		{"staged", beadtype.Bead{Status: "open", Type: "task", Labels: []string{beadtype.StageImplement}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Unplanned(&c.bead); got != c.counts {
				t.Errorf("Unplanned = %v, want %v", got, c.counts)
			}
		})
	}
}

func TestBuildSpend(t *testing.T) {
	today := digestNow.Local()
	startOfDay := DayStart(today)
	yesterday := today.Add(-24 * time.Hour)
	usd := func(v float64) *agentrun.Usage { return &agentrun.Usage{CostUSD: v, CacheRead: 1} }
	start := func(run, detail string, at time.Time) events.Event {
		return events.Event{Time: at, Event: events.RunStarted, Run: run, Detail: detail}
	}
	end := func(run, bead, detail string, u *agentrun.Usage) events.Event {
		return events.Event{Time: today, Event: events.RunEnded, Run: run, Bead: bead, Title: "T " + bead, Detail: detail, Usage: u}
	}
	for _, tt := range []struct {
		name string
		evs  []events.Event
		want Spend
		line string
	}{
		{"nothing", nil, Spend{}, "none reported"},
		{"missing counters", []events.Event{end("r", "b", "stopped", nil)}, Spend{Missing: 1}, "1 run missing usage"},
		{"only partial", []events.Event{
			end("r", "b", "interrupted", &agentrun.Usage{Input: 2, Unpriced: true}),
		}, Spend{Unpriced: 1}, "1 stopped run reported no cost"},
		{"by kind and bead", []events.Event{
			start("r1", "implement-bead new", yesterday), end("r1", "a", "stage:ci after 9m", usd(1)),
			start("r2", "review-pr review", today), end("r2", "a", "stage:changes after 3m", usd(2)),
			start("r3", "implement-bead changes", today), end("r3", "b", "stage:ci after 2m", usd(0.5)),
			{Time: today, Event: events.RefineEnded, Run: "x", Usage: usd(0.25)},
			// A repair turn's event carries no usage, and yesterday's spend is another day's.
			{Time: today, Event: events.RunRetried, Run: "r3", Bead: "b"},
			{Time: yesterday, Event: events.RunEnded, Run: "r0", Bead: "b", Usage: usd(9)},
		}, Spend{USD: 3.75,
			ByKind: []Share{{"reviews", 2}, {"new work", 1}, {"fixes", 0.5}, {"refinement", 0.25}},
			Top:    Share{`a "T a"`, 3}},
			`$3.75 at API prices (reviews $2.00, new work $1.00, fixes $0.50, refinement $0.25). Most on a "T a", $3.00`},
		{"stopped runs", []events.Event{
			start("r1", "implement-bead new", today), end("r1", "a", "interrupted: the dispatcher stopped while it ran", usd(0.5)),
			start("r2", "implement-bead new", today), end("r2", "b", "interrupted: the dispatcher stopped while it ran", &agentrun.Usage{CacheRead: 9, Unpriced: true}),
		}, Spend{USD: 0.5, ByKind: []Share{{"new work", 0.5}}, Top: Share{`a "T a"`, 0.5}, Stopped: 0.5, Unpriced: 1},
			`$0.50 at API prices (new work $0.50). Most on a "T a", $0.50. $0.50 on runs that were stopped. 1 stopped run reported no cost`},
		// Runs on agents that report no cost are counted, not priced at $0,
		// and are not stopped runs, even when stopped.
		{"runs with no price", []events.Event{
			start("r1", "implement-bead new", today), end("r1", "a", "stage:ci after 9m", usd(1)),
			start("r2", "review-pr review", today), end("r2", "b", "stage:changes after 3m", &agentrun.Usage{Input: 9, NoPrice: true}),
			start("r3", "implement-bead new", today), end("r3", "b", "interrupted: the dispatcher stopped while it ran", &agentrun.Usage{Input: 9, NoPrice: true}),
		}, Spend{USD: 1, ByKind: []Share{{"new work", 1}}, Top: Share{`a "T a"`, 1}, NoPrice: 2},
			`$1.00 at API prices (new work $1.00). Most on a "T a", $1.00. 2 runs without a known price`},
		{"only runs with no price", []events.Event{
			start("r1", "review-pr review", today), end("r1", "a", "stage:changes after 3m", &agentrun.Usage{Input: 9, NoPrice: true}),
		}, Spend{NoPrice: 1}, `1 run without a known price`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := buildSpend(UsageWindow(UsageRuns(tt.evs), startOfDay, startOfDay.AddDate(0, 0, 1)))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("buildSpend = %+v, want %+v", got, tt.want)
			}
			if l := got.Line(); l != tt.line {
				t.Errorf("Line = %q, want %q", l, tt.line)
			}
		})
	}
}

// Stopped spend is what restarts and usage limits cost: a lead's drop and a
// planning session that ended in an error are spend, not stopped runs.
func TestBuildSpendStopped(t *testing.T) {
	t.Parallel()
	today := digestNow.Local()
	startOfDay := DayStart(today)
	end := func(event, run, detail string, usd float64) events.Event {
		return events.Event{Time: today, Event: event, Run: run, Detail: detail, Usage: &agentrun.Usage{CostUSD: usd, CacheRead: 1}}
	}
	refineLimit := end(events.RefineEnded, "refine-limit", NotApplied, 16)
	refineLimit.Stop = events.StopUsageLimit
	evs := []events.Event{
		end(events.RunEnded, "drop", "stopped: the lead asked to drop it", 1),
		end(events.PlanEnded, "plan", "stopped", 2),
		end(events.RunEnded, "restart", "interrupted: the dispatcher stopped while it ran", 4),
		end(events.ReplanEnded, "replan-limit", "usage limit", 8),
		refineLimit,
		end(events.RunEnded, "run-limit", "interrupted: usage limit: Claude usage limit reached", 32),
		end(events.ReplanEnded, "replan-restart", "interrupted", 64),
		end(events.RefineEnded, "refine-failed", NotApplied, 128),
	}
	got := buildSpend(UsageWindow(UsageRuns(evs), startOfDay, startOfDay.AddDate(0, 0, 1)))
	if got.USD != 255 || got.Stopped != 4+8+16+32+64 {
		t.Errorf("buildSpend: USD %v, Stopped %v; want 255 and 124", got.USD, got.Stopped)
	}
	if want := "$124.00 on runs that were stopped"; !strings.Contains(got.Line(), want) {
		t.Errorf("Line = %q, want it to contain %q", got.Line(), want)
	}
}

func TestDigestEventDayBoundaries(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 5, 18, 0, 0, 0, time.Local)
	start := DayStart(day)
	nextMidnight := start.AddDate(0, 0, 1)
	plus5 := time.FixedZone("UTC+5", 5*3600)
	minus5 := time.FixedZone("UTC-5", -5*3600)

	for _, tc := range []struct {
		name         string
		at           time.Time
		wantIncluded bool
	}{
		{"just before local day start", start.Add(-time.Nanosecond), false},
		{"at local day start", start, true},
		{"just before local day end", nextMidnight.Add(-time.Nanosecond), true},
		{"at next local midnight", nextMidnight, false},
		{"just before local day start in offset zone", start.Add(-time.Nanosecond).In(plus5), false},
		{"at local day start in offset zone", start.In(minus5), true},
		{"just before local day end in offset zone", nextMidnight.Add(-time.Nanosecond).In(plus5), true},
		{"at next local midnight in offset zone", nextMidnight.In(minus5), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			evs := []events.Event{
				{Time: tc.at, Event: events.BeadClosed, Bead: "b-1", Title: "Bug", Detail: ClosedCannotReproduce},
				{Time: tc.at, Event: events.RunStarted, Bead: "b-2", Run: "r-1"},
				{Time: tc.at, Event: events.Escalated, Bead: "b-3"},
				{Time: tc.at, Event: events.HandedUp, Bead: "b-4"},
				{Time: tc.at, Event: events.BugEscaped, Bead: "b-5", Title: "Escaped", Link: "pr/5"},
			}
			gotPrompt := DigestPromptEvents(evs, day)
			dg := BuildDigest(nil, evs, day, day)

			wantPrompt, wantCount := 0, 0
			if tc.wantIncluded {
				wantPrompt, wantCount = len(evs), 1
			}
			if len(gotPrompt) != wantPrompt {
				t.Errorf("len(DigestPromptEvents) = %d, want %d", len(gotPrompt), wantPrompt)
			}
			if dg.Closed != wantCount || len(dg.CannotReproduce) != wantCount ||
				dg.Runs != wantCount || dg.Escalations != wantCount ||
				dg.HandUps != wantCount || len(dg.Escapes) != wantCount {
				t.Errorf("direct counts = closed:%d cannotReproduce:%d runs:%d escalations:%d handUps:%d escapes:%d, want all %d",
					dg.Closed, len(dg.CannotReproduce), dg.Runs, dg.Escalations, dg.HandUps, len(dg.Escapes), wantCount)
			}
		})
	}
}

func TestDigestPromptEventsOrderAndTrim(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 5, 18, 0, 0, 0, time.Local)
	start := DayStart(day)
	est1 := 1.25
	est2 := 0.50

	u1 := &agentrun.Usage{Input: 100, Output: 50, CacheRead: 10, CostUSD: 1.25}
	p1 := &agentrun.Pricing{
		Revision: "r1",
		Models:   []agentrun.Charge{{Model: "claude:opus", Usage: *u1, EstimatedUSD: &est1}},
	}
	u2 := &agentrun.Usage{Input: 40, Output: 20, CostUSD: 0.50}
	p2 := &agentrun.Pricing{
		Revision: "r1",
		Models:   []agentrun.Charge{{Model: "claude:haiku", Usage: *u2, EstimatedUSD: &est2}},
	}

	ev1 := events.Event{
		Time:    start.Add(time.Hour),
		Repo:    "demo",
		Bead:    "b-1",
		Title:   "First bead",
		Event:   events.RunStarted,
		Detail:  "implement-bead new",
		Text:    "full note",
		Link:    "https://github.com/o/r/pull/1",
		Run:     "r-1",
		Mode:    "new",
		Model:   "claude:opus",
		Stop:    events.StopInterrupted,
		Version: "abc1234",
		Usage:   u1,
		Pricing: p1,
	}
	ev2 := events.Event{
		Time:    start.Add(2 * time.Hour),
		Repo:    "demo",
		Bead:    "b-1",
		Title:   "First bead",
		Event:   events.RunEnded,
		Detail:  "stage:ci after 5m",
		Run:     "r-1",
		Model:   "claude:opus",
		Usage:   u1,
		Pricing: p1,
	}
	ev3 := events.Event{
		Time:    start.Add(3 * time.Hour),
		Repo:    "demo",
		Bead:    "b-2",
		Title:   "Second bead",
		Event:   events.BeadClosed,
		Detail:  "merged",
		Link:    "https://github.com/o/r/pull/2",
		Version: "def5678",
		Usage:   u2,
		Pricing: p2,
	}
	evs := []events.Event{
		{Time: start.Add(-time.Hour), Repo: "demo", Bead: "b-prev", Event: events.RunEnded, Run: "r-prev", Usage: u2, Pricing: p2},
		ev1,
		ev2,
		{Time: start.AddDate(0, 0, 1), Repo: "demo", Bead: "b-next", Event: events.RunEnded, Run: "r-next", Usage: u2, Pricing: p2},
		ev3,
	}

	got := DigestPromptEvents(evs, day)

	want := []events.Event{ev1, ev2, ev3}
	for i := range want {
		want[i].Usage, want[i].Pricing = nil, nil
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DigestPromptEvents =\n%+v\nwant:\n%+v", got, want)
	}
	for i, e := range got {
		if e.Usage != nil || e.Pricing != nil {
			t.Errorf("got[%d] retained usage=%v pricing=%v, want nil", i, e.Usage, e.Pricing)
		}
	}

	// Input events remain intact for digest accounting.
	if evs[1].Usage != u1 || evs[1].Pricing != p1 || evs[2].Usage != u1 || evs[2].Pricing != p1 || evs[4].Usage != u2 || evs[4].Pricing != p2 {
		t.Fatalf("input events mutated: %+v", evs)
	}
	dg := BuildDigest(nil, evs, day, day)
	if dg.Spend.USD != 1.25 || dg.Usage.USD != 1.25 || dg.Usage.Input != 100 || dg.Usage.Output != 50 {
		t.Errorf("BuildDigest accounting after DigestPromptEvents = spend:%+v usage:%+v, want USD=1.25 Input=100 Output=50", dg.Spend, dg.Usage)
	}
}
