package ghtype

import (
	"slices"
	"testing"
)

func TestEvaluate(t *testing.T) {
	run := func(name, status, conclusion string) Check {
		return Check{Typename: "CheckRun", Name: name, Status: status, Conclusion: conclusion}
	}
	status := func(name, state string) Check { return Check{Typename: "StatusContext", Context: name, State: state} }
	in := func(workflow string, c Check) Check { c.WorkflowName = workflow; return c }
	cases := []struct {
		name     string
		checks   []Check
		required []string
		want     string
	}{
		{"no checks", nil, nil, "pending"},
		{"a rerun later in the rollup wins", []Check{run("go", "COMPLETED", "FAILURE"), run("go", "COMPLETED", "SUCCESS")}, nil, "pass"},
		{"a rerun of the same job wins", []Check{in("ci", run("build", "COMPLETED", "FAILURE")), in("ci", run("build", "COMPLETED", "SUCCESS"))}, nil, "pass"},
		{"same name in two workflows, red then green", []Check{in("ci", run("build", "COMPLETED", "FAILURE")), in("release", run("build", "COMPLETED", "SUCCESS"))}, nil, "fail"},
		{"same name in two workflows, green then red", []Check{in("ci", run("build", "COMPLETED", "SUCCESS")), in("release", run("build", "COMPLETED", "FAILURE"))}, nil, "fail"},
		{"required name red in another workflow", []Check{in("ci", run("build", "COMPLETED", "SUCCESS")), in("release", run("build", "COMPLETED", "FAILURE"))}, []string{"build"}, "fail"},
		{"required name pending in another workflow", []Check{in("ci", run("build", "COMPLETED", "SUCCESS")), in("release", run("build", "IN_PROGRESS", ""))}, []string{"build"}, "pending"},
		{"status context", []Check{run("go", "COMPLETED", "SUCCESS"), status("ci/legacy", "ERROR")}, nil, "fail"},
		{"status context pending", []Check{status("ci/legacy", "PENDING")}, nil, "pending"},
		{"failure waits for pending", []Check{run("go", "COMPLETED", "FAILURE"), run("e2e", "IN_PROGRESS", "")}, nil, "pending"},
		{"required not reported", []Check{run("go", "COMPLETED", "SUCCESS")}, []string{"go", "e2e"}, "pending"},
		{"only required count", []Check{run("go", "COMPLETED", "SUCCESS"), run("lint", "COMPLETED", "FAILURE")}, []string{"go"}, "pass"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Evaluate(tc.checks, tc.required); got.State != tc.want {
				t.Errorf("got %+v, want state %q", got, tc.want)
			}
		})
	}
	ci := Evaluate([]Check{run("go", "COMPLETED", "FAILURE"), run("e2e", "IN_PROGRESS", ""), run("lint", "COMPLETED", "SUCCESS")}, nil)
	if len(ci.Failed) != 1 || ci.Failed[0].Name != "go" || len(ci.Pending) != 1 || ci.Pending[0].Name != "e2e" {
		t.Errorf("failed and pending: %+v", ci)
	}
	if ci := Evaluate([]Check{run("go", "COMPLETED", "SUCCESS")}, []string{"go", "e2e", "lint"}); !slices.Equal(ci.Missing, []string{"e2e", "lint"}) {
		t.Errorf("missing: %+v", ci)
	}
	if ci := Evaluate([]Check{run("evals", "WAITING", "")}, nil); ci.State != CIPending || len(ci.Pending) != 1 || !ci.Pending[0].AwaitingApproval() {
		t.Errorf("a check waiting for approval is not pending: %+v", ci)
	}
	if ci := Evaluate(nil, nil); ci.Missing != nil {
		t.Errorf("no required names, nothing missing: %+v", ci)
	}
}

func TestCheckKey(t *testing.T) {
	a := Check{Typename: "CheckRun", WorkflowName: "A", Name: "build"}
	b := Check{Typename: "CheckRun", WorkflowName: "B", Name: "build"}
	a2 := Check{Typename: "CheckRun", WorkflowName: "A", Name: "build", Conclusion: "FAILURE"}
	s1 := Check{Typename: "StatusContext", Context: "build"}
	s2 := Check{Typename: "StatusContext", Context: "build", State: "FAILURE"}
	if a.Key() == b.Key() {
		t.Errorf("same label in different workflows had equal keys: %+v", a.Key())
	}
	if a.Key() != a2.Key() {
		t.Errorf("same workflow and label differed: %+v != %+v", a.Key(), a2.Key())
	}
	if s1.Key() != s2.Key() {
		t.Errorf("same status context differed: %+v != %+v", s1.Key(), s2.Key())
	}
	if s1.Key() == a.Key() {
		t.Errorf("status context matched workflow check run: %+v", s1.Key())
	}
}
