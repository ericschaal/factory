package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

// line builds a stage:merge view approved at reviewed, first verdict at since.
func line(id, head, reviewed string, since time.Time, valid bool) View {
	p := pr(head)
	p.URL = "https://github.com/o/r/pull/" + id
	return View{Bead: bead(id, beadtype.StageMerge), State: st(), PR: p, CI: ghtype.CI{State: "pass"}, Main: ghtype.CI{State: "pass"},
		Approval: Approval{Reviewed: reviewed, Since: since, Valid: valid}}
}

// A stage:merge bead that could not be observed may be the head: the line
// waits, so the next PR is neither merged, updated nor queued past it. A
// bead's own facts are still acted on.
func TestMergeLineHeldByUnobserved(t *testing.T) {
	cases := []struct {
		name   string
		queue  bool
		behind bool
		merged bool
		want   string // b's action
	}{
		{"would merge", false, false, false, "Merge"},
		{"would update", false, true, false, "UpdateBranch"},
		{"would queue", true, false, false, "Enqueue"},
		{"merged PR is closed out", false, false, true, "PostMerge"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.AutoMerge, p.MergeQueue = true, c.queue
			b := line("b", "b1", "b1", t0.Add(time.Minute), true)
			b.BaseAhead = c.behind
			if c.merged {
				b.PR.State = "MERGED"
			}
			if got := describe(MergeLine([]View{b}, nil, p, t0)["b"]); got != c.want {
				t.Fatalf("all observed: %s, want %s", got, c.want)
			}
			want := c.want
			if !c.merged {
				want = "Wait"
			}
			got := MergeLine([]View{b}, []string{"a"}, p, t0)["b"]
			if describe(got) != want {
				t.Fatalf("a unobserved: %s, want %s", describe(got), want)
			}
			if w, ok := got.(Wait); ok && !strings.Contains(w.Reason, "a could not be observed") {
				t.Errorf("reason %q does not name a", w.Reason)
			}
		})
	}
}

// The #120 case: two approved PRs; the first merges, the second falls behind
// and is updated; CI reruns on the clean update and it merges with no new review.
func TestMergeLinePR120(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	a := line("a", "a1", "a1", t0, true)
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	got := MergeLine([]View{b, a}, nil, p, t0)
	if describe(got["a"]) != "Merge" || describe(got["b"]) != "Wait" {
		t.Fatalf("tick 1: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	// a merged; b is now behind main.
	a.PR.State = "MERGED"
	b.BaseAhead = true
	got = MergeLine([]View{a, b}, nil, p, t0)
	if describe(got["a"]) != "PostMerge" || describe(got["b"]) != "UpdateBranch" {
		t.Fatalf("tick 2: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	// Updated on GitHub: new head b2, a clean update of b1. CI reruns.
	b.PR.HeadRefOid, b.BaseAhead, b.CI.State = "b2", false, "pending"
	got = MergeLine([]View{b}, nil, p, t0)
	if describe(got["b"]) != "Wait" {
		t.Fatalf("tick 3: %s", describe(got["b"]))
	}
	b.CI.State = "pass"
	got = MergeLine([]View{b}, nil, p, t0)
	if m, ok := got["b"].(Merge); !ok || m.Head != "b2" || m.Method != "merge" {
		t.Fatalf("tick 4: %#v", got["b"])
	}
}

// The head of the line is updated whenever main has commits it lacks, even
// green and with auto-merge on, on a repo whose rules do not require PRs to
// be up to date: its CI must run against the main it merges into. Once up to
// date, a clean update keeps the review and only CI reruns.
func TestMergeLineHeadBehindMain(t *testing.T) {
	for _, c := range []struct {
		name      string
		head      string // a2 is a clean update of the reviewed a1
		baseAhead bool
		ci        string
		want      string
	}{
		{"green and behind is updated, not merged", "a1", true, "pass", "UpdateBranch"},
		{"pending and behind is updated", "a1", true, "pending", "UpdateBranch"},
		{"green and up to date merges", "a1", false, "pass", "Merge"},
		{"after a clean update CI reruns", "a2", false, "pending", "Wait"},
		{"after a clean update green merges", "a2", false, "pass", "Merge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.AutoMerge = true
			v := line("a", c.head, "a1", t0, true)
			v.BaseAhead, v.CI.State = c.baseAhead, c.ci
			got := MergeLine([]View{v}, nil, p, t0)["a"]
			if describe(got) != c.want {
				t.Fatalf("%s (%+v), want %s", describe(got), got, c.want)
			}
			if u, ok := got.(UpdateBranch); ok {
				if u.Head != c.head {
					t.Errorf("update at %s, want %s", u.Head, c.head)
				}
				if u.Reason != "" {
					t.Errorf("merge line UpdateBranch.Reason = %q, want empty", u.Reason)
				}
			}
		})
	}
}

// Main is red: the head of the line fails the same check, so it waits out of
// the line, and the PR behind it (a fix for main, green) merges.
func TestMergeLineNotHeldByRedMain(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	red := []ghtype.Check{{Typename: "CheckRun", Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}}
	a := line("a", "a1", "a1", t0, true)
	a.CI = ghtype.CI{State: "fail", Failed: red}
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	a.Main, b.Main = ghtype.CI{State: "fail", Failed: red}, ghtype.CI{State: "fail", Failed: red}
	got := MergeLine([]View{a, b}, nil, p, t0)
	if describe(got["a"]) != "Wait" || describe(got["b"]) != "Merge" {
		t.Fatalf("a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	// Main is green again: a is the PR's own red, triaged at the head.
	a.Main, b.Main = ghtype.CI{State: "pass"}, ghtype.CI{State: "pass"}
	got = MergeLine([]View{a, b}, nil, p, t0)
	if describe(got["a"]) != "Move:stage:changes" || describe(got["b"]) != "Wait" {
		t.Fatalf("green main: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
}

// A red PR behind a green main is updated from main before its failures go to
// the author, at stage ci, at stage review, and at the head of the merge line.
func TestRedPRBehindGreenMain(t *testing.T) {
	redCI := ghtype.CI{State: ghtype.CIFail, Failed: []ghtype.Check{{Typename: "CheckRun", Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}}}
	greenMain := ghtype.CI{State: ghtype.CIPass}
	t.Run("Decide", func(t *testing.T) {
		for _, c := range []struct {
			name      string
			stage     string
			baseAhead bool
			want      string
		}{
			{"stage ci behind green main", beadtype.StageCI, true, "UpdateBranch"},
			{"stage review behind green main", beadtype.StageReview, true, "UpdateBranch"},
			{"stage ci up to date", beadtype.StageCI, false, "Move:stage:changes"},
			{"stage review up to date", beadtype.StageReview, false, "Move:stage:changes"},
		} {
			t.Run(c.name, func(t *testing.T) {
				v := View{Bead: bead("b", c.stage), State: st(), PR: pr("h1"), CI: redCI, Main: greenMain, BaseAhead: c.baseAhead}
				got := Decide(v, policy())
				if describe(got) != c.want {
					t.Fatalf("got %s (%+v), want %s", describe(got), got, c.want)
				}
				if u, ok := got.(UpdateBranch); ok {
					if u.Head != "h1" || u.Reason == "" {
						t.Errorf("UpdateBranch = %+v, want head h1 with reason", u)
					}
				}
			})
		}
	})
	t.Run("MergeLine", func(t *testing.T) {
		for _, c := range []struct {
			name      string
			baseAhead bool
			atHead    bool
			want      string
		}{
			{"head of line behind green main", true, true, "UpdateBranch"},
			{"head of line up to date", false, true, "Move:stage:changes"},
			{"behind head of line waits", true, false, "Wait"},
		} {
			t.Run(c.name, func(t *testing.T) {
				p := policy()
				p.AutoMerge = true
				target := line("a", "a1", "a1", t0, true)
				target.CI, target.Main, target.BaseAhead = redCI, greenMain, c.baseAhead
				views := []View{target}
				if c.atHead {
					views = append(views, line("b", "b1", "b1", t0.Add(time.Minute), true))
				} else {
					target.Approval.Since = t0.Add(time.Minute)
					views = []View{line("lead", "l1", "l1", t0, true), target}
				}
				got := MergeLine(views, nil, p, t0)["a"]
				if describe(got) != c.want {
					t.Fatalf("got %s (%+v), want %s", describe(got), got, c.want)
				}
				if u, ok := got.(UpdateBranch); ok {
					if u.Head != "a1" || u.Reason == "" {
						t.Errorf("UpdateBranch = %+v, want head a1 with reason", u)
					}
				}
			})
		}
	})
}

func TestMergeLineChangedDiffGoesBackToReview(t *testing.T) {
	v := line("a", "a2", "a1", t0, false)
	if describe(MergeLine([]View{v}, nil, policy(), t0)["a"]) != "Move:stage:ci" {
		t.Fatal("want CI, then a new review")
	}
}

// New code since the approval wins over a conflict: CI first, as before the
// prelude was shared.
func TestMergeLineChangedDiffBeforeConflict(t *testing.T) {
	v := line("a", "a2", "a1", t0, false)
	v.PR.Mergeable = "CONFLICTING"
	if got := describe(MergeLine([]View{v}, nil, policy(), t0)["a"]); got != "Move:stage:ci" {
		t.Fatalf("got %s, want Move:stage:ci", got)
	}
}

func TestMergeLineConflictGoesToAuthor(t *testing.T) {
	v := line("a", "a1", "a1", t0, true)
	v.PR.Mergeable = "CONFLICTING"
	m, ok := MergeLine([]View{v}, nil, policy(), t0)["a"].(Move)
	if !ok || m.To != beadtype.StageChanges || !strings.HasPrefix(m.Handoff, "update from main") {
		t.Fatalf("%#v", m)
	}
}

// A PR that returns to the line with an earlier place waits while a later
// PR's clean update is in flight, then goes first.
func TestMergeLineUpdatingHeadIsNotOvertaken(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	returning := line("early", "e1", "e1", t0, true)
	updating := line("late", "l2", "l1", t0.Add(time.Hour), true) // l2 is a clean update of l1
	updating.CI.State = "pending"
	got := MergeLine([]View{returning, updating}, nil, p, t0)
	if describe(got["late"]) != "Wait" || !strings.Contains(got["early"].(Wait).Reason, "position 2") {
		t.Fatalf("early=%#v late=%#v", got["early"], got["late"])
	}
	updating.CI.State = "pass"
	got = MergeLine([]View{returning, updating}, nil, p, t0)
	if describe(got["late"]) != "Merge" || describe(got["early"]) != "Wait" {
		t.Fatalf("early=%s late=%s", describe(got["early"]), describe(got["late"]))
	}
}

func TestMergeLineAutoMergeOff(t *testing.T) {
	got := MergeLine([]View{line("a", "a1", "a1", t0, true)}, nil, policy(), t0)
	if describe(got["a"]) != "ReadyToMerge" {
		t.Fatal(describe(got["a"]))
	}
}

func TestMergeLineHeadFailsCI(t *testing.T) {
	a := line("a", "a2", "a1", t0, true)
	a.CI = ghtype.CI{State: "fail", Failed: []ghtype.Check{{Name: "e2e", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/9/job/1"}}}
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	got := MergeLine([]View{a, b}, nil, policy(), t0)
	if m, ok := got["a"].(Move); !ok || m.To != beadtype.StageChanges {
		t.Fatalf("a failed check at the head goes to the author: %#v", got["a"])
	}
	if describe(got["b"]) != "Wait" {
		t.Fatalf("b moves up next tick, once a has left: %s", describe(got["b"]))
	}
}

func TestMergeLineNativeQueue(t *testing.T) {
	for _, c := range []struct {
		name      string
		autoMerge bool
		want      string
	}{
		{"auto-merge on", true, "Enqueue"},
		{"auto-merge off waits for the lead", false, "ReadyToMerge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.MergeQueue = true
			p.AutoMerge = c.autoMerge
			a, b := line("a", "a1", "a1", t0, true), line("b", "b1", "b1", t0.Add(time.Minute), true)
			b.BaseAhead = true
			got := MergeLine([]View{a, b}, nil, p, t0)
			if describe(got["a"]) != c.want || describe(got["b"]) != c.want {
				t.Fatalf("a=%s b=%s, want %s", describe(got["a"]), describe(got["b"]), c.want)
			}
		})
	}
}

func TestStuck(t *testing.T) {
	v := line("a", "a1", "a1", t0, true)
	if len(Stuck([]View{v}, policy(), t0.Add(23*time.Hour))) != 0 || len(Stuck([]View{v}, policy(), t0.Add(25*time.Hour))) != 1 {
		t.Fatal("stuck after 24h")
	}
}

// The head of the line whose checks a usage limit stopped waits for the
// reset out of the line, red and unmerged, and the PR behind it merges.
func TestMergeLineNotHeldByLimit(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	reset := t0.Add(time.Hour)
	a := line("a", "a1", "a1", t0, true)
	a.CI = ghtype.CI{State: "fail", Failed: []ghtype.Check{failed("FAILURE")}}
	a.CILogs = map[int64]string{a.CI.Failed[0].RunID(): LimitLine(reset)}
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	a.Now, b.Now = t0, t0
	got := MergeLine([]View{a, b}, nil, p, t0)
	if describe(got["a"]) != "Wait" || describe(got["b"]) != "Merge" {
		t.Fatalf("before the reset: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	a.Now = reset
	if got := MergeLine([]View{a}, nil, p, reset); describe(got["a"]) != "Rerun:limit" {
		t.Fatalf("at the reset: a=%s", describe(got["a"]))
	}
	// A new push while it waits: CI runs at the new head as usual.
	a.PR.HeadRefOid, a.CI, a.Approval.Valid = "a2", ghtype.CI{State: "pending"}, false
	if got := MergeLine([]View{a}, nil, p, t0); describe(got["a"]) != "Move:stage:ci" {
		t.Fatalf("new head: a=%s", describe(got["a"]))
	}
}
