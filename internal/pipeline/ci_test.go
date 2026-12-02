package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

func failed(conclusion string) github.Check {
	return github.Check{Typename: "CheckRun", Name: "rust (macos-26)", Status: "COMPLETED", Conclusion: conclusion,
		DetailsURL: "https://github.com/o/r/actions/runs/46842742683/job/143327200199"}
}

func ciView(conclusion string, reruns ...string) View {
	var cs []runrec.Comment
	for _, kind := range reruns {
		cs = append(cs, rec(t0, "run: d", "skill: dispatcher", "mode: rerun", "head: h1", "rerun: "+kind, "checks: rust (macos-26)"))
	}
	return View{Bead: bead("b", beads.StageCI), History: hist(cs...), PR: pr("h1"),
		CI: github.CI{State: "fail", Failed: []github.Check{failed(conclusion)}}}
}

func TestTriageCI(t *testing.T) {
	cases := []struct {
		name string
		v    View
		want string
	}{
		{"cancelled: rerun", ciView("CANCELLED"), "Rerun:infra"},
		{"timed out: rerun", ciView("TIMED_OUT"), "Rerun:infra"},
		{"cancelled twice: rerun again", ciView("CANCELLED", "infra"), "Rerun:infra"},
		{"cancelled after the limit: lead", ciView("CANCELLED", "infra", "infra"), "Escalate"},
		{"failure: one rerun to verify", ciView("FAILURE"), "Rerun:verify"},
		{"failure after a cancelled rerun: verify", ciView("FAILURE", "infra"), "Rerun:verify"},
		{"failed again after verify: author", ciView("FAILURE", "verify"), "Move:stage:changes"},
	}
	for _, c := range cases {
		if got := describe(Decide(c.v, policy())); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	// A new head starts a fresh count.
	v := ciView("FAILURE", "verify")
	v.PR.HeadRefOid = "h2"
	if got := describe(Decide(v, policy())); got != "Rerun:verify" {
		t.Errorf("new head: %s", got)
	}
	// Not an Actions job: cannot be rerun from here.
	v = ciView("FAILURE")
	v.CI.Failed[0].DetailsURL = "https://ci.example.com/build/1"
	if got := describe(Decide(v, policy())); got != "Move:stage:changes" {
		t.Errorf("external CI: %s", got)
	}
}

func TestFlakyFiledWhenRerunPasses(t *testing.T) {
	v := ciView("FAILURE", "verify")
	v.CI = github.CI{State: "pass"}
	a, ok := Decide(v, policy()).(WithFollowups)
	if !ok || len(a.Beads) != 1 || a.Beads[0].Title != "Fix flaky CI check: rust (macos-26)" || describe(a.Then) != "Move:stage:review" {
		t.Fatalf("%#v", Decide(v, policy()))
	}
	// An infra rerun that passes is not a flake.
	v = ciView("CANCELLED", "infra")
	v.CI = github.CI{State: "pass"}
	if got := describe(Decide(v, policy())); got != "Move:stage:review" {
		t.Fatalf("infra pass: %s", got)
	}
}

func TestEvaluateWaitsForPendingBeforeFailing(t *testing.T) {
	ci := github.Evaluate([]github.Check{failed("CANCELLED"), {Typename: "CheckRun", Name: "e2e", Status: "IN_PROGRESS"}}, nil)
	if ci.State != "pending" || len(ci.Failed) != 1 {
		t.Fatalf("%+v", ci)
	}
}
