package pipeline

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestNoChecks(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	old, recent := now.Add(-NoChecksAfter-time.Minute), now.Add(-time.Minute)
	checked := pr("h1")
	checked.Checks = []ghtype.Check{{Typename: "CheckRun", Name: "go", Status: "QUEUED"}}
	closed := pr("h1")
	closed.State = "CLOSED"
	conflict := pr("h1")
	conflict.Mergeable = "CONFLICTING"
	cases := []struct {
		name    string
		stage   string
		pr      *ghtype.PR
		updated time.Time
		headAt  time.Time
		want    bool
	}{
		{"no checks for long", beadtype.StageCI, pr("h1"), old, time.Time{}, true},
		{"no checks yet", beadtype.StageCI, pr("h1"), recent, time.Time{}, false},
		{"a check reported", beadtype.StageCI, checked, old, time.Time{}, false},
		{"not at ci", beadtype.StageReview, pr("h1"), old, time.Time{}, false},
		{"no PR", beadtype.StageCI, nil, old, time.Time{}, false},
		{"closed PR", beadtype.StageCI, closed, old, time.Time{}, false},
		{"conflicting PR", beadtype.StageCI, conflict, old, time.Time{}, false},
		{"no record", beadtype.StageCI, pr("h1"), time.Time{}, time.Time{}, false},
		{"a new head restarts the clock", beadtype.StageCI, pr("h1"), old, recent, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := View{Bead: bead("b", c.stage), PR: c.pr, State: State{Updated: c.updated}, HeadAt: c.headAt}
			if c.pr != nil {
				v.CI = ghtype.Evaluate(c.pr.Checks, nil)
			}
			if got := NoChecks(v, now); got != c.want {
				t.Errorf("got %v", got)
			}
		})
	}
}

// Checks reported, but a required one never did: nothing runs, so the bead
// waits on it only until NoChecksAfter.
func TestNoChecksRequiredMissing(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	old := now.Add(-NoChecksAfter - time.Minute)
	check := func(status, conclusion string) ghtype.Check {
		return ghtype.Check{Typename: "CheckRun", Name: "go", Status: status, Conclusion: conclusion}
	}
	required := []string{"go", "e2e"}
	cases := []struct {
		name  string
		check ghtype.Check
		want  bool
	}{
		{"a required check never reported", check("COMPLETED", "SUCCESS"), true},
		{"a check queued", check("QUEUED", ""), false},
		{"a check in progress", check("IN_PROGRESS", ""), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pr("h1")
			p.Checks = []ghtype.Check{c.check}
			v := View{Bead: bead("b", beadtype.StageCI), PR: p, State: State{Updated: old}, CI: ghtype.Evaluate(p.Checks, required)}
			if got := NoChecks(v, now); got != c.want {
				t.Errorf("got %v (CI %+v)", got, v.CI)
			}
		})
	}
	for _, ci := range []ghtype.CI{{State: ghtype.CIPass}, {State: ghtype.CIFail, Failed: []ghtype.Check{check("COMPLETED", "FAILURE")}}} {
		t.Run("CI "+ci.State, func(t *testing.T) {
			v := View{Bead: bead("b", beadtype.StageCI), PR: pr("h1"), State: State{Updated: old}, CI: ci}
			if NoChecks(v, now) {
				t.Error("finished CI is not stalled")
			}
		})
	}
}

// The lead's notice names the required checks that never reported.
func TestNoChecksLine(t *testing.T) {
	for _, c := range []struct {
		name string
		ci   ghtype.CI
		want string
	}{
		{"required checks missing", ghtype.CI{State: ghtype.CIPending, Missing: []string{"e2e", "lint"}}, "required checks that never reported: e2e, lint."},
		{"no check at all", ghtype.CI{State: ghtype.CIPending}, "no check has reported."},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NoChecksLine(c.ci); !strings.HasSuffix(got, c.want) || !strings.Contains(got, "30 minutes") {
				t.Errorf("%q, want it to end with %q", got, c.want)
			}
		})
	}
}

func TestRestartCI(t *testing.T) {
	cases := []struct {
		name       string
		baseAhead  bool
		events     []Event
		want       bool
		wantMethod string
	}{
		{"the base moved past the head", true, nil, true, RestartUpdate},
		{"nothing to update uses an empty commit", false, nil, true, RestartEmptyCommit},
		{"a restart left the PR at this head", true, []Event{restart(1, "h1")}, false, RestartUpdate},
		{"a restart at this head with nothing to update", false, []Event{restart(1, "h1")}, false, RestartEmptyCommit},
		{"a restart at another head", true, []Event{restart(1, "h0")}, true, RestartUpdate},
		{"a restart at another head with nothing to update", false, []Event{restart(1, "h0")}, true, RestartEmptyCommit},
		{"the lead answered since the restart", true, []Event{restart(1, "h1"), answerAt(2)}, true, RestartUpdate},
		{"the lead answered since the restart with nothing to update", false, []Event{restart(1, "h1"), answerAt(2)}, true, RestartEmptyCommit},
		{"a question is no restart", true, []Event{stalled(1, "h1")}, true, RestartUpdate},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := View{PR: pr("h1"), BaseAhead: c.baseAhead, State: fold(c.events...)}
			if got := RestartCI(v); got != c.want {
				t.Errorf("RestartCI = %v, want %v", got, c.want)
			}
			if got := RestartFor(v); got.Head != "h1" || got.Method != c.wantMethod {
				t.Errorf("RestartFor = %+v, want head h1 method %s", got, c.wantMethod)
			}
		})
	}
}

func TestAfterRestartFailure(t *testing.T) {
	for _, tc := range []struct {
		method             string
		conflict, noAnswer bool
		ci, merge          RestartFailureAction
	}{
		{RestartUpdate, false, false, RestartRetryAndNotify, RestartCountAsUsed},
		{RestartUpdate, false, true, RestartRetryAndNotify, RestartRetry},
		{RestartUpdate, true, false, RestartToAuthor, RestartToAuthor},
		{RestartUpdate, true, true, RestartToAuthor, RestartRetry},
		{RestartEmptyCommit, false, false, RestartRetryAndNotify, RestartCountAsUsed},
		{RestartEmptyCommit, false, true, RestartRetryAndNotify, RestartRetry},
		{RestartEmptyCommit, true, false, RestartRetryAndNotify, RestartCountAsUsed},
		{RestartEmptyCommit, true, true, RestartRetryAndNotify, RestartRetry},
	} {
		if got := AfterRestartFailure(tc.method, false, tc.conflict, tc.noAnswer); got != tc.ci {
			t.Errorf("CI %s conflict=%v noAnswer=%v: got %v, want %v", tc.method, tc.conflict, tc.noAnswer, got, tc.ci)
		}
		if got := AfterRestartFailure(tc.method, true, tc.conflict, tc.noAnswer); got != tc.merge {
			t.Errorf("merge %s conflict=%v noAnswer=%v: got %v, want %v", tc.method, tc.conflict, tc.noAnswer, got, tc.merge)
		}
	}
}

func TestRestartWording(t *testing.T) {
	long := errors.New("gh: refused\n\t(HTTP 422) " + strings.Repeat("x", 400))
	shortened := "gh: refused (HTTP 422) " + strings.Repeat("x", 277) + "…"
	for _, tc := range []struct {
		method, detail, handoff, refused, logName string
	}{
		{
			method:  RestartUpdate,
			detail:  "update at h1",
			handoff: "no check running at h1; merged trunk into the branch to start CI",
			refused: "no check running at h1; updating the branch from trunk to start CI failed: ",
			logName: "update branch",
		},
		{
			method:  RestartEmptyCommit,
			detail:  "empty commit at h1",
			handoff: "no check running at h1; added an empty commit to start CI",
			refused: "no check running at h1; adding an empty commit to start CI failed: ",
			logName: "empty commit",
		},
	} {
		t.Run(tc.method, func(t *testing.T) {
			a := RestartChecks{Head: "h1", Method: tc.method}
			for _, c := range []struct{ name, got, want string }{
				{"detail", RestartDetail(a), tc.detail},
				{"handoff", RestartHandoff(a, "trunk"), tc.handoff},
				{"refused handoff", RestartRefusedHandoff(a, "trunk", errors.New("HTTP 422")), tc.refused + "HTTP 422"},
				{"refused handoff, long error", RestartRefusedHandoff(a, "trunk", long), tc.refused + shortened},
				{"log name", RestartLogName(a), tc.logName},
			} {
				if c.got != c.want {
					t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
				}
			}
		})
	}
}

// restart is the dispatcher's record of a CI restart at minute m that left
// the PR at head.
func restart(m int, head string) Event {
	at := t0.Add(time.Duration(m) * time.Minute)
	return recW(at, runrec.Write{Run: "d", Mode: runrec.ModeStalled, Outcome: beadtype.StageMerge, Head: head, Started: at, Ended: at})
}

// stalled is the record of the question asked at minute m about head.
func stalled(m int, head string) Event {
	at := t0.Add(time.Duration(m) * time.Minute)
	return recW(at, runrec.Write{Run: "d", Mode: runrec.ModeStalled, Outcome: beadtype.NeedsHuman, Head: head, Started: at, Ended: at})
}

func answerAt(m int) Event {
	return Event{At: t0.Add(time.Duration(m) * time.Minute), Answer: "OK"}
}

// A PR in the merge line waits on checks with nothing running: after
// NoChecksAfter, CI is restarted once (updating from the base when it is
// ahead, otherwise adding an empty commit), then the lead is asked; the
// lead's answer starts it over. It runs under GitHub's merge queue so cases
// with baseAhead reach waitChecks instead of UpdateBranch.
func TestMergeLineStalledChecks(t *testing.T) {
	deadline := int(NoChecksAfter / time.Minute)
	cases := []struct {
		name      string
		es        []Event
		head      string
		headAt    int // minutes after t0
		ci        ghtype.CI
		baseAhead bool
		at        int
		want      string
	}{
		{"inside the deadline waits", nil, "h1", 0, ghtype.CI{State: "pending"}, true, deadline, "Wait"},
		{"past the deadline updates when base is ahead", nil, "h1", 0, ghtype.CI{State: "pending"}, true, deadline + 1, "RestartChecks:update"},
		{"past the deadline adds empty commit when base is not ahead", nil, "h1", 0, ghtype.CI{State: "pending"}, false, deadline + 1, "RestartChecks:empty-commit"},
		{"a check running waits", nil, "h1", 0, ghtype.CI{State: "pending", Pending: []ghtype.Check{{Name: "go", Status: "IN_PROGRESS"}}}, true, deadline + 1, "Wait"},
		{"a required check missing restarts CI", nil, "h1", 0, ghtype.CI{State: "pending", Missing: []string{"e2e"}}, true, deadline + 1, "RestartChecks:update"},
		{"a required check missing with nothing to update adds empty commit", nil, "h1", 0, ghtype.CI{State: "pending", Missing: []string{"e2e"}}, false, deadline + 1, "RestartChecks:empty-commit"},
		{"no commit time waits", nil, "h1", -1, ghtype.CI{State: "pending"}, true, deadline + 1, "Wait"},
		{"the restart gets its own deadline", hist(restart(deadline+1, "h2")), "h2", 0, ghtype.CI{State: "pending"}, true, 2*deadline + 1, "Wait"},
		{"the empty-commit restart gets its own deadline", hist(restart(deadline+1, "h2")), "h2", 0, ghtype.CI{State: "pending"}, false, 2*deadline + 1, "Wait"},
		{"quiet after the restart asks the lead", hist(restart(deadline+1, "h2")), "h2", 0, ghtype.CI{State: "pending"}, true, 2*deadline + 2, "Escalate"},
		{"quiet after the empty-commit restart asks the lead", hist(restart(deadline+1, "h2")), "h2", 0, ghtype.CI{State: "pending"}, false, 2*deadline + 2, "Escalate"},
		{"a failed restart at the same head asks the lead", hist(restart(deadline+1, "h1")), "h1", 0, ghtype.CI{State: "pending"}, true, 2*deadline + 2, "Escalate"},
		{"a failed empty-commit restart at the same head asks the lead", hist(restart(deadline+1, "h1")), "h1", 0, ghtype.CI{State: "pending"}, false, 2*deadline + 2, "Escalate"},
		{"the lead's answer starts the deadline over", hist(restart(deadline+1, "h2"), stalled(2*deadline+2, "h2"), answerAt(100)), "h2", 0, ghtype.CI{State: "pending"}, true, 100 + deadline, "Wait"},
		{"after the answer CI is restarted again", hist(restart(deadline+1, "h2"), stalled(2*deadline+2, "h2"), answerAt(100)), "h2", 0, ghtype.CI{State: "pending"}, true, 100 + deadline + 1, "RestartChecks:update"},
		{"after the answer CI is restarted again with empty commit", hist(restart(deadline+1, "h2"), stalled(2*deadline+2, "h2"), answerAt(100)), "h2", 0, ghtype.CI{State: "pending"}, false, 100 + deadline + 1, "RestartChecks:empty-commit"},
		{"a restart at another head counts nothing", hist(restart(deadline+1, "h0")), "h1", 0, ghtype.CI{State: "pending"}, true, deadline + 1, "RestartChecks:update"},
		{"a restart at another head counts nothing when base is not ahead", hist(restart(deadline+1, "h0")), "h1", 0, ghtype.CI{State: "pending"}, false, deadline + 1, "RestartChecks:empty-commit"},
		{"green is handed to the queue", nil, "h1", 0, ghtype.CI{State: "pass"}, true, deadline + 1, "Enqueue"},
	}
	p := policy()
	p.AutoMerge, p.MergeQueue = true, true
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := line("a", c.head, c.head, t0, true)
			v.State, v.CI, v.BaseAhead = fold(c.es...), c.ci, c.baseAhead
			if c.headAt >= 0 {
				v.HeadAt = t0.Add(time.Duration(c.headAt) * time.Minute)
			}
			got := MergeLine([]View{v}, nil, p, t0.Add(time.Duration(c.at)*time.Minute))["a"]
			if describe(got) != c.want {
				t.Fatalf("%s (%+v), want %s", describe(got), got, c.want)
			}
			if r, ok := got.(RestartChecks); ok && r.Head != c.head {
				t.Errorf("restart at %s, want %s", r.Head, c.head)
			}
		})
	}
}

// The question names the required checks that never reported.
func TestMergeLineStalledChecksQuestion(t *testing.T) {
	for _, c := range []struct {
		name    string
		missing []string
		want    string
		options int // the second names required_checks only when a check is missing
	}{
		{"required checks missing", []string{"e2e", "lint"}, "never reported: e2e, lint", 3},
		{"no check at all", nil, "no check has reported", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := line("a", "h1", "h1", t0, true)
			v.State, v.CI, v.HeadAt = fold(restart(0, "h1")), ghtype.CI{State: "pending", Missing: c.missing}, t0
			e, ok := MergeLine([]View{v}, nil, policy(), t0.Add(NoChecksAfter+time.Minute))["a"].(Escalate)
			if !ok || e.Question == nil || e.Mode != runrec.ModeStalled {
				t.Fatalf("%+v, want an escalation with a question", e)
			}
			if !strings.Contains(e.Question.Ask, c.want) || !strings.Contains(e.Handoff, c.want) {
				t.Errorf("ask %q, handoff %q lack %q", e.Question.Ask, e.Handoff, c.want)
			}
			if n := len(e.Question.Options); n != c.options || strings.Contains(e.Question.Options[1].Choice, "required_checks") != (c.options == 3) {
				t.Errorf("options %+v, want %d", e.Question.Options, c.options)
			}
		})
	}
}

// With a merge queue, a PR anywhere in the line waits on stalled checks the
// same way: restarting once, then asking the lead.
func TestMergeQueueStalledChecks(t *testing.T) {
	p := policy()
	p.MergeQueue, p.AutoMerge = true, true
	a, b := line("a", "a1", "a1", t0, true), line("b", "b1", "b1", t0.Add(time.Minute), true)
	b.CI, b.HeadAt = ghtype.CI{State: "pending", Missing: []string{"e2e"}}, t0
	got := MergeLine([]View{a, b}, nil, p, t0.Add(NoChecksAfter+time.Minute))
	if describe(got["a"]) != "Enqueue" || describe(got["b"]) != "RestartChecks:empty-commit" {
		t.Fatalf("before restart: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	b.State = fold(restart(0, "b1"))
	got = MergeLine([]View{a, b}, nil, p, t0.Add(NoChecksAfter+time.Minute))
	if describe(got["a"]) != "Enqueue" || describe(got["b"]) != "Escalate" {
		t.Fatalf("after restart: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
}
