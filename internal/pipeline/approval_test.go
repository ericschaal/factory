package pipeline

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

func TestWaitingApproval(t *testing.T) {
	run := func(name, status string) ghtype.Check {
		return ghtype.Check{Typename: "CheckRun", Name: name, Status: status}
	}
	waiting := []ghtype.Check{run("go", "IN_PROGRESS"), run("evals", "WAITING")}
	running := []ghtype.Check{run("go", "IN_PROGRESS"), run("evals", "QUEUED")}
	cases := []struct {
		name   string
		stage  string
		state  string
		checks []ghtype.Check
		want   []string
	}{
		{"waiting at ci", beadtype.StageCI, ghtype.PROpen, waiting, []string{"evals"}},
		{"waiting at merge", beadtype.StageMerge, ghtype.PROpen, waiting, []string{"evals"}},
		{"queued and in progress only", beadtype.StageCI, ghtype.PROpen, running, nil},
		{"closed PR", beadtype.StageCI, "CLOSED", waiting, nil},
		{"another stage", beadtype.StageImplement, ghtype.PROpen, waiting, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pr("h1")
			p.State, p.Checks = c.state, c.checks
			v := View{Bead: bead("b", c.stage), PR: p, CI: ghtype.Evaluate(p.Checks, nil)}
			if got := WaitingApproval(v); !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	if got := WaitingApproval(View{Bead: bead("b", beadtype.StageCI)}); got != nil {
		t.Errorf("no PR: got %q", got)
	}
	if line := WaitingApprovalLine([]string{"evals", "e2e"}); !strings.Contains(line, "evals, e2e") || !strings.Contains(line, "approve") {
		t.Errorf("line %q does not name the checks and the approval", line)
	}
}
