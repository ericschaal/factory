package pipeline

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

const macos = "rust (macos-26)"

func failed(conclusion string) ghtype.Check {
	return ghtype.Check{Typename: "CheckRun", Name: macos, Status: "COMPLETED", Conclusion: conclusion,
		DetailsURL: "https://github.com/o/r/actions/runs/46842742683/job/143327200199"}
}

// ciView is a red CI at head h1 with the given records before it.
func ciView(conclusion string, records ...Event) View {
	return View{Bead: bead("b", beadtype.StageCI), State: st(records...), PR: pr("h1"),
		CI: ghtype.CI{State: "fail", Failed: []ghtype.Check{failed(conclusion)}}, Main: ghtype.CI{State: "pass"}}
}

func TestCIObservations(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		stage, changes, status string
		base, log              bool
	}{
		{beadtype.StageCI, "", ghtype.CIFail, true, true},
		{beadtype.StageCI, "", ghtype.CIPending, true, false},
		{beadtype.StageCI, "", ghtype.CIPass, false, false},
		{beadtype.StageReview, "", ghtype.CIFail, true, true},
		{beadtype.StageMerge, "", ghtype.CIPass, true, false},
		{beadtype.StageChanges, ChangesCI, ghtype.CIFail, true, true},
		{beadtype.StageChanges, ChangesReview, ghtype.CIFail, false, false},
		{beadtype.StageChanges, ChangesUpdate, ghtype.CIFail, false, false},
	} {
		v := ciView("FAILURE")
		v.Bead, v.State.Changes = bead("b", tt.stage), tt.changes
		if tt.status != ghtype.CIFail {
			v.CI = ghtype.CI{State: tt.status}
		}
		_, inspect := CheckToInspect(v, policy())
		if base := NeedsBase(v); base != tt.base || inspect != tt.log {
			t.Errorf("%s %s %s: read base=%t, log=%t", tt.stage, tt.changes, tt.status, base, inspect)
		}
	}
}

func TestRerunPropagation(t *testing.T) {
	t.Parallel()
	request := func(kind, conclusion string) Event {
		return recW(t0, runrec.Write{Run: "d", Mode: runrec.ModeRerun, Head: "h1", Ended: t0,
			Rerun: RerunFacts(Rerun{Kind: kind, Checks: []ghtype.Check{failed(conclusion)}})})
	}
	infra := request(RerunInfra, "CANCELLED")
	flaky := request(RerunFlaky, "FAILURE")
	claim := authorRec("h1", "flaky: "+macos)
	for _, tt := range []struct {
		name string
		view View
		age  time.Duration
		want string
	}{
		{"same job", ciView("CANCELLED", infra), time.Second, "Wait"},
		{"same job at cap", ciView("CANCELLED", infra, infra), time.Second, "Wait"},
		{"new job", rerunJobs(ciView("CANCELLED", infra)), time.Second, "Rerun:infra"},
		{"refused", ciView("CANCELLED", infra), time.Minute, "Rerun:infra"},
		{"refused at cap", ciView("CANCELLED", infra, infra), time.Minute, "Escalate"},
		{"lead answered", ciView("CANCELLED", infra, leadRec("try again")), time.Second, "Rerun:infra"},
		{"flaky", ciView("FAILURE", claim, flaky), time.Second, "Wait"},
		{"new job after flake", rerunJobs(ciView("FAILURE", claim, flaky)), time.Second, "Move:stage:changes"},
		{"lost access to old registry log", ciView("FAILURE", request(RerunInfra, "FAILURE")), time.Second, "Wait"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := tt.view
			v.Now = t0.Add(tt.age)
			if got := describe(Decide(v, policy())); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
			if _, inspect := CheckToInspect(v, policy()); inspect && tt.want == "Wait" {
				t.Error("downloaded the old job's log again")
			}
		})
	}
}

func TestCIFailureEvidence(t *testing.T) {
	const prefix = "== " + macos + "\n" + `2026-01-01T10:00:00Z docker: Error response from daemon: Head "https://registry.example/v2/base/manifests/stable": `
	const exit = "\n2026-01-01T10:00:01Z ##[error]Process completed with exit code 125.\n"
	const timeout = prefix + `Get "https://auth.example/token": context deadline exceeded (Client.Timeout exceeded while awaiting headers)` + exit
	for _, tt := range []struct {
		name, log, want string
	}{
		{"pull token timeout", timeout, "Rerun:infra"},
		{"registry server error", prefix + "received unexpected HTTP status: 500 Internal Server Error" + exit, "Rerun:infra"},
		{"bad tag", prefix + "manifest unknown" + exit, "Move:stage:changes"},
		{"access denied", prefix + "received unexpected HTTP status: 403 Forbidden" + exit, "Move:stage:changes"},
		{"test timeout", "== " + macos + "\ncontext deadline exceeded" + exit, "Move:stage:changes"},
		{"earlier failure", timeout + "##[error]Process completed with exit code 1.", "Move:stage:changes"},
		{"another job", strings.Replace(timeout, macos, "build", 1), "Move:stage:changes"},
		{"multiple jobs", "== " + macos + "\nFAIL\n\n" + timeout, "Move:stage:changes"},
		{"no log", "", "Move:stage:changes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := ciView("FAILURE")
			if c, ok := CheckToInspect(v, policy()); !ok || c != v.CI.Failed[0] {
				t.Fatal("did not request the failed workflow's log")
			}
			v.FailedLog = tt.log
			if got := describe(Decide(v, policy())); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
	v := ciView("FAILURE", rerunRec("infra"), rerunRec("infra"))
	v.FailedLog = timeout
	if got := describe(Decide(v, policy())); got != "Escalate" {
		t.Errorf("exhausted infra retries: %s", got)
	}
	v.State = Step(v.State, leadRec("Rerun"))
	v.Bead = bead("b", beadtype.StageChanges)
	v.State.Changes = ChangesCI
	if _, ok := CheckToInspect(v, policy()); !ok || describe(Decide(v, policy())) != "Rerun:infra" {
		t.Fatal("a bead already sent to changes must rerun the job after the lead's answer")
	}
	for _, state := range []string{ghtype.CIPending, ghtype.CIPass} {
		v.CI = ghtype.CI{State: state}
		if got := describe(Decide(v, policy())); got != "Move:stage:ci" {
			t.Errorf("CI %s after the answer: %s", state, got)
		}
		v.State.Changes = ChangesReview
		if got := describe(Decide(v, policy())); got != "Start" {
			t.Errorf("still owes review changes: %s", got)
		}
		v.State.Changes = ChangesCI
	}
}

// onMain sets the checks named to fail at the default branch's head.
func onMain(v View, names ...string) View {
	for _, n := range names {
		c := failed("FAILURE")
		c.Name = n
		v.Main.Failed = append(v.Main.Failed, c)
	}
	v.Main.State = "fail"
	return v
}

func withMain(v View, main ghtype.CI) View { v.Main = main; return v }

func aged(v View, age time.Duration) View { v.MainAge = age; return v }

func unread(v View) View { v.Main = ghtype.CI{}; return v }

func behind(v View) View { v.BaseAhead = true; return v }

// running is main's new head with the check not finished yet.
func running(v View) View {
	c := failed("")
	c.Status = "IN_PROGRESS"
	v.Main = ghtype.CI{State: "pending", Pending: []ghtype.Check{c}}
	return v
}

func inWorkflow(v View, workflow, name string) View { //nolint:unparam // the cases name both workflows to compare them
	v.CI.Failed[0].WorkflowName = workflow
	v.CI.Failed[0].Name = name
	return v
}

func onMainIn(v View, workflow, name string) View {
	c := failed("FAILURE")
	c.WorkflowName = workflow
	c.Name = name
	v.Main.Failed = append(v.Main.Failed, c)
	v.Main.State = "fail"
	return v
}

func runningIn(v View, workflow, name string) View {
	c := failed("")
	c.WorkflowName = workflow
	c.Name = name
	c.Status = "IN_PROGRESS"
	v.Main = ghtype.CI{State: "pending", Pending: []ghtype.Check{c}}
	return v
}

func statusFail(ctx string) ghtype.Check {
	return ghtype.Check{Typename: "StatusContext", Context: ctx, State: "FAILURE", TargetURL: "https://ci.example.com/1"}
}

func cancelledOnMain(v View) View {
	v.Main = ghtype.CI{State: "fail", Failed: []ghtype.Check{failed("CANCELLED")}}
	return v
}

func rerunRec(kind string) Event {
	return rec(t0, "run: d", "skill: dispatcher", "mode: rerun", "head: h1", "rerun: "+kind, "checks: "+macos)
}

// leadRec is the lead's answer.
func leadRec(text string) Event { return answer(text) }

func authorRec(head string, extra ...string) Event {
	return rec(t0, append([]string{"run: r", "skill: implement-bead", "mode: changes", "model: claude:claude-sonnet-5-5", "head: " + head,
		"handoff: fails on main too; the test races on a shared port"}, extra...)...)
}

func TestMainRedNotice(t *testing.T) {
	named := func(n, conclusion string) ghtype.Check { c := failed(conclusion); c.Name = n; return c }
	cases := []struct {
		name string
		main ghtype.CI
		want []string
	}{
		{"not read", ghtype.CI{}, nil},
		{"pass", ghtype.CI{State: "pass"}, nil},
		{"a failure while others run", ghtype.CI{State: "pending", Failed: []ghtype.Check{named("go", "FAILURE")}}, nil},
		{"only cancelled or timed out", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "CANCELLED"), named("e2e", "TIMED_OUT")}}, nil},
		{"failed by code", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "FAILURE"), named("e2e", "CANCELLED"), named("lint", "FAILURE")}}, []string{"go", "lint"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MainRedNotice(c.main); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// An implement brief names a check main failed by its code even while
// another still runs there; the notice and the levels wait for it to settle.
func TestMainFailed(t *testing.T) {
	named := func(n, conclusion string) ghtype.Check { c := failed(conclusion); c.Name = n; return c }
	cases := []struct {
		name string
		main ghtype.CI
		want []string
	}{
		{"not read", ghtype.CI{}, nil},
		{"pass", ghtype.CI{State: "pass"}, nil},
		{"a failure while another runs", ghtype.CI{State: "pending", Failed: []ghtype.Check{named("go", "FAILURE")}}, []string{"go"}},
		{"only cancelled or timed out", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "CANCELLED"), named("e2e", "TIMED_OUT")}}, nil},
		{"failed by code", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "FAILURE"), named("e2e", "CANCELLED")}}, []string{"go"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MainFailed(c.main); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMainStalledNotice(t *testing.T) {
	stuck := running(View{}).Main
	cases := []struct {
		name string
		main ghtype.CI
		age  time.Duration
		want []string
	}{
		{"running inside the limit", stuck, MainRunLimit, nil},
		{"running past the limit", stuck, MainRunLimit + time.Minute, []string{macos}},
		{"nothing running past the limit", ghtype.CI{State: "pass"}, MainRunLimit + time.Minute, nil},
		{"not read", ghtype.CI{}, MainRunLimit + time.Minute, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MainStalledNotice(c.main, c.age); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestTriageCI(t *testing.T) {
	mixed := ciView("CANCELLED")
	mixed.CI.Failed = append(mixed.CI.Failed, failed("FAILURE"))
	cases := []struct {
		name string
		v    View
		want string
	}{
		{"cancelled: rerun", ciView("CANCELLED"), "Rerun:infra"},
		{"timed out: rerun", ciView("TIMED_OUT"), "Rerun:infra"},
		{"cancelled once more: rerun", ciView("CANCELLED", rerunRec("infra")), "Rerun:infra"},
		{"cancelled after the limit: lead", ciView("CANCELLED", rerunRec("infra"), rerunRec("infra")), "Escalate"},
		{"cancelled after the lead's answer: rerun", ciView("CANCELLED", rerunRec("infra"), rerunRec("infra"), leadRec("Fixed the runners.")), "Rerun:infra"},
		{"cancelled again after the answer's reruns: lead", ciView("CANCELLED", rerunRec("infra"), leadRec("Fixed the runners."), rerunRec("infra"), rerunRec("infra")), "Escalate"},
		{"a failed check: straight to the author", ciView("FAILURE"), "Move:stage:changes"},
		{"failed check, main green, behind main: update branch", behind(ciView("FAILURE")), "UpdateBranch"},
		{"failed check and infra, main green, behind main: update branch", behind(mixed), "UpdateBranch"},
		{"only infra failures, main green, behind main: rerun", behind(ciView("CANCELLED")), "Rerun:infra"},
		{"fails on main too, behind main: wait", behind(onMain(ciView("FAILURE"), macos)), "Wait"},
		{"main pending, behind main: wait", behind(running(ciView("FAILURE"))), "Wait"},
		{"main pending past limit, behind main: author", behind(aged(running(ciView("FAILURE")), MainRunLimit+time.Minute)), "Move:stage:changes"},
		{"main pending without check past limit, behind main: author", behind(aged(withMain(ciView("FAILURE"), ghtype.CI{State: "pending"}), MainChecksAfter+time.Minute)), "Move:stage:changes"},
		{"main fails another check, behind main: author", behind(onMain(ciView("FAILURE"), "e2e")), "Move:stage:changes"},
		{"author called it flaky: rerun, no bead yet", ciView("FAILURE", authorRec("h1", "flaky: "+macos)), "Rerun:flaky"},
		{"flaky claim for another head: author", ciView("FAILURE", authorRec("h0", "flaky: "+macos)), "Move:stage:changes"},
		{"flaky claim for another check: author", ciView("FAILURE", authorRec("h1", "flaky: e2e")), "Move:stage:changes"},
		{"failed again after the flaky rerun: author", ciView("FAILURE", authorRec("h1", "flaky: "+macos), rerunRec("flaky")), "Move:stage:changes"},
		{"fails on main too: wait", onMain(ciView("FAILURE"), macos), "Wait"},
		{"fails on main too, called flaky: wait, no rerun", onMain(ciView("FAILURE", authorRec("h1", "flaky: "+macos)), macos), "Wait"},
		{"fails on main too after a flaky rerun: wait", onMain(ciView("FAILURE", authorRec("h1", "flaky: "+macos), rerunRec("flaky")), macos), "Wait"},
		{"cancelled, and main fails it: wait, no rerun", onMain(ciView("CANCELLED"), macos), "Wait"},
		{"main fails another check: author", onMain(ciView("FAILURE"), "e2e"), "Move:stage:changes"},
		{"main's checks not read: wait", unread(ciView("FAILURE")), "Wait"},
		{"cancelled, main not read: wait", unread(ciView("CANCELLED")), "Wait"},
		{"still running on main's new head: wait", running(ciView("FAILURE")), "Wait"},
		{"main's new head has no checks yet: wait", withMain(ciView("FAILURE"), ghtype.CI{State: "pending"}), "Wait"},
		{"main pending without the check, young: wait", aged(withMain(ciView("FAILURE"), ghtype.CI{State: "pending"}), MainChecksAfter-time.Minute), "Wait"},
		{"main pending without the check past the limit: author", aged(withMain(ciView("FAILURE"), ghtype.CI{State: "pending"}), MainChecksAfter+time.Minute), "Move:stage:changes"},
		{"still running on main inside its limit: wait", aged(running(ciView("FAILURE")), MainRunLimit), "Wait"},
		{"still running on main past its limit: author", aged(running(ciView("FAILURE")), MainRunLimit+time.Minute), "Move:stage:changes"},
		{"main settled green without the check: author", withMain(ciView("FAILURE"), ghtype.CI{State: "pass"}), "Move:stage:changes"},
		{"main only cancelled it: author", cancelledOnMain(ciView("FAILURE")), "Move:stage:changes"},
		{"fails on main only in another workflow: author", onMainIn(inWorkflow(ciView("FAILURE"), "A", "build"), "B", "build"), "Move:stage:changes"},
		{"fails on main in the same workflow: wait", onMainIn(inWorkflow(ciView("FAILURE"), "A", "build"), "A", "build"), "Wait"},
		{"still running on main in the same workflow inside its limit: wait", aged(runningIn(inWorkflow(ciView("FAILURE"), "A", "build"), "A", "build"), MainRunLimit), "Wait"},
		{"still running on main only in another workflow past MainChecksAfter: author", aged(runningIn(inWorkflow(ciView("FAILURE"), "A", "build"), "B", "build"), MainChecksAfter+time.Minute), "Move:stage:changes"},
		{"status context fails on main too: wait", withMain(View{Bead: bead("b", beadtype.StageCI), PR: pr("h1"), CI: ghtype.CI{State: "fail", Failed: []ghtype.Check{statusFail("ci/legacy")}}}, ghtype.CI{State: "fail", Failed: []ghtype.Check{statusFail("ci/legacy")}}), "Wait"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := Decide(c.v, policy())
			if got := describe(a); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
			if u, ok := a.(UpdateBranch); ok {
				if u.Head != c.v.PR.HeadRefOid {
					t.Errorf("UpdateBranch.Head = %q, want %q", u.Head, c.v.PR.HeadRefOid)
				}
				if u.Reason == "" {
					t.Errorf("UpdateBranch.Reason is empty")
				}
			}
		})
	}
	// Only one of the PR's failed checks fails on main: the other is the PR's.
	v2 := onMain(ciView("FAILURE"), macos)
	other := failed("FAILURE")
	other.Name = "e2e"
	v2.CI.Failed = append(v2.CI.Failed, other)
	if got := describe(Decide(v2, policy())); got != "Move:stage:changes" {
		t.Errorf("one of two fails on main: %s", got)
	}
	// Not an Actions job: cannot be rerun from here.
	v := ciView("FAILURE", authorRec("h1", "flaky: "+macos))
	v.CI.Failed[0].DetailsURL = "https://ci.example.com/build/1"
	if got := describe(Decide(v, policy())); got != "Move:stage:changes" {
		t.Errorf("external CI: %s", got)
	}
}

// passView is CI green at head h1 after the given records.
func passView(stage string, records ...Event) View {
	return View{Bead: bead("b", stage), State: st(records...), PR: pr("h1"), CI: ghtype.CI{State: "pass"}}
}

// flakyRerun is the dispatcher's typed record of the flaky rerun at h1.
func flakyRerun() Event {
	return recW(t0, runrec.Write{Run: "d", Mode: runrec.ModeRerun, Head: "h1",
		Rerun: RerunFacts(Rerun{Head: "h1", Kind: RerunFlaky, Checks: []ghtype.Check{failed("FAILURE")}})})
}

// rerunJobs gives the failed jobs the new links a rerun gives them.
func rerunJobs(v View) View {
	for i := range v.CI.Failed {
		v.CI.Failed[i].DetailsURL += "1"
	}
	return v
}

// A PR-only check the author showed fails the same on the untouched base
// fails again after the rerun, or cannot be rerun: the PR waits at CI instead of going back to
// an author who could only say so again. A failure outside that claim, or a
// base that moved on green, still goes the usual way.
func TestOnBaseFailsAgain(t *testing.T) {
	onBase := authorRec("h1", "flaky: "+macos, "on_base: "+macos)
	lint := failed("FAILURE")
	lint.Name = "lint"
	both := func(v View) View { v.CI.Failed = append(v.CI.Failed, lint); return v }
	behind := func(v View) View { v.BaseAhead = true; return v }
	external := func(v View) View { v.CI.Failed[0].DetailsURL = "https://ci.example.com/build/1"; return v }
	cases := []struct {
		name string
		v    View
		want string
	}{
		{"on the base, failed again: waits at CI", rerunJobs(ciView("FAILURE", onBase, flakyRerun())), "Wait"},
		{"not on the base, failed again: author", rerunJobs(ciView("FAILURE", authorRec("h1", "flaky: "+macos), flakyRerun())), "Move:stage:changes"},
		{"on the base, before the rerun: rerun", ciView("FAILURE", onBase), "Rerun:flaky"},
		{"another check failed too: author", both(rerunJobs(ciView("FAILURE", authorRec("h1", "flaky: "+macos+" | lint", "on_base: "+macos), flakyRerun()))), "Move:stage:changes"},
		{"external status on the base, no Actions run: waits at CI", external(ciView("FAILURE", onBase)), "Wait"},
		{"external status not on the base: author", external(ciView("FAILURE", authorRec("h1", "flaky: "+macos))), "Move:stage:changes"},
		{"claimed code failure beside an unclaimed cancelled external check: author", func() View {
			v := ciView("FAILURE", onBase)
			c := failed("CANCELLED")
			c.Name, c.DetailsURL = "deploy-preview", "https://ci.example.com/build/2"
			v.CI.Failed = append(v.CI.Failed, c)
			return v
		}(), "Move:stage:changes"},
		{"external status on the base, base moved on green: update", behind(external(ciView("FAILURE", onBase))), "UpdateBranch"},
		{"on the base, base moved on green: update", behind(rerunJobs(ciView("FAILURE", onBase, flakyRerun()))), "UpdateBranch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := describe(Decide(c.v, policy())); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// A flaky rerun GitHub refused leaves the failed jobs with the links the
// rerun recorded: the checks never ran again, so they did not fail again.
func TestRefusedFlakyRerun(t *testing.T) {
	claim := authorRec("h1", "flaky: "+macos)
	refused := func(n int, more ...Event) View {
		recs := []Event{claim}
		for range n {
			recs = append(recs, flakyRerun())
		}
		return ciView("FAILURE", append(recs, more...)...)
	}
	cases := []struct {
		name    string
		v       View
		want    string
		handoff string
	}{
		{"refused once: rerun again", refused(1), "Rerun:flaky", ""},
		{"refused up to the limit: rerun again", refused(MaxInfraReruns), "Rerun:flaky", ""},
		{"refused past the limit: lead, not rerun", refused(MaxInfraReruns + 1), "Escalate", "GitHub did not rerun the checks"},
		{"refused past the limit, after the lead's answer: rerun again", refused(MaxInfraReruns+1, leadRec("GitHub is up.")), "Rerun:flaky", ""},
		{"rerun ran and failed: author", rerunJobs(refused(1)), "Move:stage:changes", "It failed again after the rerun"},
		{"ran after refusals and failed: author", rerunJobs(refused(MaxInfraReruns + 1)), "Move:stage:changes", "It failed again after the rerun"},
		{"rerun record without job links: author", ciView("FAILURE", claim, rerunRec("flaky")), "Move:stage:changes", "It failed again after the rerun"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := Decide(c.v, policy())
			if got := describe(a); got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
			var handoff string
			switch x := a.(type) {
			case Move:
				handoff = x.Handoff
			case Escalate:
				handoff = x.Handoff
				if strings.Contains(handoff, "failed again") {
					t.Errorf("handoff %q says it failed again", handoff)
				}
			}
			if !strings.Contains(handoff, c.handoff) {
				t.Errorf("handoff %q, want it to say %q", handoff, c.handoff)
			}
		})
	}
}

// found is the dispatcher's record of the flaky check's bead found at head.
func found(head string) Event {
	return recW(t0, runrec.Write{Run: "d", Mode: runrec.ModeFound, Head: head,
		Found: []runrec.Bead{{Title: "Fix flaky CI check: " + macos, Type: "bug", Priority: 2}}})
}

// "Fix flaky CI check" is filed only once the rerun passes at that head.
func TestFlakyBeadOnlyAfterRerunPasses(t *testing.T) {
	claim := authorRec("h1", "flaky: "+macos)
	cases := []struct {
		name string
		v    View
		want string
	}{
		{"claimed, not rerun yet: no bead", ciView("FAILURE", claim), "Rerun:flaky"},
		{"rerun failed: author, no bead", rerunJobs(ciView("FAILURE", claim, flakyRerun())), "Move:stage:changes"},
		{"rerun passed: bead, then review", passView(beadtype.StageCI, claim, flakyRerun()), "Followups+Move:stage:review"},
		{"rerun record without job links passed: bead", passView(beadtype.StageCI, claim, rerunRec("flaky")), "Followups+Move:stage:review"},
		{"pass with no flaky rerun: no bead", passView(beadtype.StageCI, claim), "Move:stage:review"},
		{"pass after an infra rerun: no bead", passView(beadtype.StageCI, claim, rerunRec("infra")), "Move:stage:review"},
		{"flaky rerun at another head: no bead", passView(beadtype.StageCI, authorRec("h2", "flaky: "+macos), flakyRerun()), "Move:stage:review"},
		{"beads already found: none again", passView(beadtype.StageCI, claim, flakyRerun(), found("h1")), "Move:stage:review"},
		{"found at another head: bead", passView(beadtype.StageCI, claim, flakyRerun(), found("h0")), "Followups+Move:stage:review"},
		{"rerun of a check the base fails too passed: no bead", passView(beadtype.StageCI, authorRec("h1", "flaky: "+macos, "on_base: "+macos), flakyRerun()), "Move:stage:review"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := describe(Decide(c.v, policy())); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
	// The merge line files it too, ahead of what it does with the PR.
	m := passView(beadtype.StageMerge, claim, flakyRerun())
	m.Approval = Approval{Reviewed: "h1", Since: t0, Valid: true}
	got := MergeLine([]View{m}, nil, policy(), t0)["b"]
	if describe(got) != "Followups+ReadyToMerge" {
		t.Errorf("merge line: %s", describe(got))
	}
	// The lead's list still sees the PR as ready to merge.
	if _, ok := Final(got).(ReadyToMerge); !ok {
		t.Errorf("final: %#v", Final(got))
	}
}

func TestFlakyBeadCarriesEvidence(t *testing.T) {
	a := Decide(passView(beadtype.StageCI, authorRec("h1", "flaky: "+macos), flakyRerun()), policy()).(WithFollowups)
	b := a.Beads[0]
	if a.Head != "h1" {
		t.Errorf("head %q, want h1", a.Head)
	}
	if len(a.Beads) != 1 || b.Title != "Fix flaky CI check: "+macos || b.DiscoveredFrom != "b" ||
		!strings.Contains(b.Description, "races on a shared port") || !strings.Contains(b.Description, failed("FAILURE").Link()) {
		t.Fatalf("%+v", a.Beads)
	}
}

// A check that failed alongside the flaky one but was not claimed (an infra
// failure) gets no bead.
func TestFlakyBeadOnlyForClaimedChecks(t *testing.T) {
	both := recW(t0, runrec.Write{Run: "d", Mode: runrec.ModeRerun, Head: "h1",
		Rerun: &runrec.Rerun{Kind: RerunFlaky, Checks: []string{"lint", macos}}})
	a := Decide(passView(beadtype.StageCI, authorRec("h1", "flaky: "+macos), both), policy()).(WithFollowups)
	if len(a.Beads) != 1 || a.Beads[0].Title != "Fix flaky CI check: "+macos {
		t.Fatalf("%+v", a.Beads)
	}
}

func TestEvaluateWaitsForPendingBeforeFailing(t *testing.T) {
	ci := ghtype.Evaluate([]ghtype.Check{failed("CANCELLED"), {Typename: "CheckRun", Name: "e2e", Status: "IN_PROGRESS"}}, nil)
	if ci.State != "pending" || len(ci.Failed) != 1 {
		t.Fatalf("%+v", ci)
	}
}

func TestMainHeadAge(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		prev      MainHead
		sha       string
		committed time.Time
		want      time.Duration
		wantSeen  time.Time
	}{
		{"old commit seen just now", MainHead{}, "a", now.Add(-2 * time.Hour), 0, now},
		{"fresh commit counts from the commit", MainHead{Sha: "a", Seen: now.Add(-10 * time.Minute)}, "a", now.Add(-5 * time.Minute), 5 * time.Minute, now.Add(-10 * time.Minute)},
		{"same sha on a later tick grows", MainHead{Sha: "a", Seen: now.Add(-40 * time.Minute)}, "a", now.Add(-3 * time.Hour), 40 * time.Minute, now.Add(-40 * time.Minute)},
		{"new sha resets", MainHead{Sha: "a", Seen: now.Add(-40 * time.Minute)}, "b", now.Add(-3 * time.Hour), 0, now},
		{"commit clock ahead", MainHead{}, "a", now.Add(time.Minute), -time.Minute, now},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			age, rec := MainHeadAge(c.prev, c.sha, c.committed, now)
			if age != c.want {
				t.Errorf("age = %v, want %v", age, c.want)
			}
			if want := (MainHead{Sha: c.sha, Seen: c.wantSeen}); rec != want {
				t.Errorf("record = %+v, want %+v", rec, want)
			}
		})
	}
}
