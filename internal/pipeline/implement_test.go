package pipeline

import (
	"errors"
	"reflect"
	"strings"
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
		state       State
		out         contract.Implement
		held        []string
		wantAct     Action
		wantHandoff string
	}{
		{
			name:        "done from implement",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: "done"}, Summary: "  implemented feature X\n"},
			wantAct:     Move{From: beadtype.StageImplement, To: beadtype.StageCI},
			wantHandoff: "implemented feature X",
		},
		{
			name:        "done from changes",
			stage:       beadtype.StageChanges,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: "done"}, Summary: "fixed review item 1"},
			wantAct:     Move{From: beadtype.StageChanges, To: beadtype.StageCI},
			wantHandoff: "fixed review item 1",
		},
		{
			name:        "done with held workflow changes",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: "done"}, Summary: "x"},
			held:        []string{".github/workflows/ci.yml"},
			wantAct:     Escalate{Question: WorkflowQuestion([]string{".github/workflows/ci.yml"})},
			wantHandoff: "not pushed: the change touches .github/",
		},
		{
			name:        "flaky ignores held files: nothing is pushed",
			stage:       beadtype.StageChanges,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: "flaky"}},
			held:        []string{".github/x"},
			wantAct:     Move{From: beadtype.StageChanges, To: beadtype.StageCI},
			wantHandoff: "flaky",
		},
		{
			name:        "flaky",
			stage:       beadtype.StageChanges,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: "flaky", Flaky: &contract.Flaky{Checks: []string{"test", "e2e"}, Evidence: "timeout in unrelated package"}}},
			wantAct:     Move{From: beadtype.StageChanges, To: beadtype.StageCI},
			wantHandoff: "flaky: test, e2e: timeout in unrelated package",
		},
		{
			name:        "escalate",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: "escalate", Question: q}},
			wantAct:     Escalate{Question: q},
			wantHandoff: "escalated: " + q.Proposal,
		},
		{
			name:        "advanced from implement",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAdvanced, Advanced: "lock ordering needs deeper reasoning"}},
			wantAct:     HandUp{Stage: beadtype.StageImplement},
			wantHandoff: "handed up to the advanced models: lock ordering needs deeper reasoning",
		},
		{
			name:        "advanced from changes",
			stage:       beadtype.StageChanges,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAdvanced, Advanced: "race in retry path"}},
			wantAct:     HandUp{Stage: beadtype.StageChanges},
			wantHandoff: "handed up to the advanced models: race in retry path",
		},
		{
			name:        "first reshape sends back to Shaping",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "  store/sqlite.go was replaced by store/jsonfile.go\n"}},
			wantAct:     Reshape{Stage: beadtype.StageImplement, Reason: "store/sqlite.go was replaced by store/jsonfile.go"},
			wantHandoff: "sent back to refinement: store/sqlite.go was replaced by store/jsonfile.go",
		},
		{
			name:        "second reshape escalates naming both reasons",
			stage:       beadtype.StageImplement,
			state:       State{Reshaped: "store/sqlite.go was replaced by store/jsonfile.go"},
			out:         contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "JSONStore.Save now takes a context"}},
			wantAct:     Escalate{Question: ReshapeQuestion("store/sqlite.go was replaced by store/jsonfile.go", "JSONStore.Save now takes a context")},
			wantHandoff: "sent back to refinement a second time: JSONStore.Save now takes a context",
		},
		{
			name:        "already-done closes without PR",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAlreadyDone, AlreadyDone: "  cli/flags.go:12 already parses --limit  "}},
			wantAct:     Close{Reason: "Already done: cli/flags.go:12 already parses --limit", Detail: ClosedAlreadyDone},
			wantHandoff: "already on the base branch: cli/flags.go:12 already parses --limit",
		},
		{
			name:        "cannot-reproduce closes without PR",
			stage:       beadtype.StageImplement,
			out:         contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeCannotReproduce, CannotReproduce: " ran the steps on main; the list paginates "}},
			wantAct:     Close{Reason: "Cannot reproduce: ran the steps on main; the list paginates", Detail: ClosedCannotReproduce},
			wantHandoff: "cannot reproduce: ran the steps on main; the list paginates",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			act, handoff := DecideImplement(c.stage, c.state, c.out, c.held)
			if !reflect.DeepEqual(act, c.wantAct) {
				t.Errorf("action = %#v, want %#v", act, c.wantAct)
			}
			if handoff != c.wantHandoff {
				t.Errorf("handoff = %q, want %q", handoff, c.wantHandoff)
			}
		})
	}
}

func TestReshapeQuestion(t *testing.T) {
	first := "store/sqlite.go was replaced by store/jsonfile.go"
	second := "JSONStore.Save now takes a context"
	q := ReshapeQuestion(first, second)
	if !strings.Contains(q.Ask, first) || !strings.Contains(q.Ask, second) {
		t.Errorf("Ask = %q, want both %q and %q", q.Ask, first, second)
	}
	r := contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeEscalate, Question: q}}
	if err := r.Check(contract.ImplementInput{Mode: contract.ModeNew, Base: "main"}, contract.Worktree{Clean: true}); err != nil {
		t.Errorf("ReshapeQuestion failed contract.Implement.Check: %v", err)
	}
}

func TestReshapeRefused(t *testing.T) {
	reason := "store/sqlite.go was replaced by store/jsonfile.go"
	why := errors.New("cannot reshape: it would be replanning, not shaping")
	e, handoff := ReshapeRefused(reason, why)
	if !strings.Contains(e.Question.Ask, reason) || !strings.Contains(e.Question.Ask, why.Error()) {
		t.Errorf("Ask = %q, want %q and %q", e.Question.Ask, reason, why)
	}
	if !strings.Contains(handoff, reason) {
		t.Errorf("handoff = %q, want %q", handoff, reason)
	}
	r := contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeEscalate, Question: e.Question}}
	if err := r.Check(contract.ImplementInput{Mode: contract.ModeNew, Base: "main"}, contract.Worktree{Clean: true}); err != nil {
		t.Errorf("ReshapeRefused's question failed contract.Implement.Check: %v", err)
	}
}
