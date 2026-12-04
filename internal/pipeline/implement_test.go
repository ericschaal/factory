package pipeline

import (
	"reflect"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestDecideImplement(t *testing.T) {
	q := &contract.Question{
		Proposal: "I'll split this into two beads so each PR stays small.",
		Ask:      "The change touches two subsystems.",
		Options:  []contract.Option{{Choice: "Split"}, {Choice: "One PR"}},
		Pick:     "A",
		Why:      "smaller diffs review faster",
	}
	cases := []struct {
		name        string
		stage       string
		out         contract.Implement
		held        []string
		wantAct     Action
		wantHandoff string
	}{
		{
			name:        "done from implement",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: "done", Summary: "  implemented feature X\n"},
			wantAct:     Move{From: beadtype.StageImplement, To: beadtype.StageCI},
			wantHandoff: "implemented feature X",
		},
		{
			name:        "done from changes",
			stage:       beadtype.StageChanges,
			out:         contract.Implement{Outcome: "done", Summary: "fixed review item 1"},
			wantAct:     Move{From: beadtype.StageChanges, To: beadtype.StageCI},
			wantHandoff: "fixed review item 1",
		},
		{
			name:        "done with held workflow changes",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: "done", Summary: "x"},
			held:        []string{".github/workflows/ci.yml"},
			wantAct:     Escalate{Question: WorkflowQuestion([]string{".github/workflows/ci.yml"})},
			wantHandoff: "not pushed: the change touches .github/",
		},
		{
			name:        "flaky ignores held files: nothing is pushed",
			stage:       beadtype.StageChanges,
			out:         contract.Implement{Outcome: "flaky"},
			held:        []string{".github/x"},
			wantAct:     Move{From: beadtype.StageChanges, To: beadtype.StageCI},
			wantHandoff: "flaky",
		},
		{
			name:  "flaky",
			stage: beadtype.StageChanges,
			out: contract.Implement{
				Outcome: "flaky",
				Flaky:   &contract.Flaky{Checks: []string{"test", "e2e"}, Evidence: "timeout in unrelated package"},
			},
			wantAct:     Move{From: beadtype.StageChanges, To: beadtype.StageCI},
			wantHandoff: "flaky: test, e2e: timeout in unrelated package",
		},
		{
			name:        "escalate",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: "escalate", Question: q},
			wantAct:     Escalate{Question: q},
			wantHandoff: "escalated: " + q.Proposal,
		},
		{
			name:        "advanced from implement",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.OutcomeAdvanced, Advanced: "lock ordering needs deeper reasoning"},
			wantAct:     HandUp{Stage: beadtype.StageImplement},
			wantHandoff: "handed up to the advanced models: lock ordering needs deeper reasoning",
		},
		{
			name:        "advanced from changes",
			stage:       beadtype.StageChanges,
			out:         contract.Implement{Outcome: contract.OutcomeAdvanced, Advanced: "race in retry path"},
			wantAct:     HandUp{Stage: beadtype.StageChanges},
			wantHandoff: "handed up to the advanced models: race in retry path",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			act, handoff := DecideImplement(c.stage, c.out, c.held)
			if !reflect.DeepEqual(act, c.wantAct) {
				t.Errorf("action = %#v, want %#v", act, c.wantAct)
			}
			if handoff != c.wantHandoff {
				t.Errorf("handoff = %q, want %q", handoff, c.wantHandoff)
			}
		})
	}
}
