package pipeline

import (
	"fmt"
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
		out         contract.Implement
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
			act, handoff := DecideImplement(&beadtype.Bead{Labels: []string{c.stage}}, c.out, []string{"internal/x.go"})
			if !reflect.DeepEqual(act, c.wantAct) {
				t.Errorf("action = %#v, want %#v", act, c.wantAct)
			}
			if handoff != c.wantHandoff {
				t.Errorf("handoff = %q, want %q", handoff, c.wantHandoff)
			}
		})
	}
}

func TestPushHold(t *testing.T) {
	many := make([]string, 12)
	for i := range many {
		many[i] = fmt.Sprintf(".github/workflows/w%02d.yml", i)
	}
	cases := []struct {
		name    string
		labels  []string
		changed []string
		// want is what the lead is told changed, "" when the branch is pushed.
		want string
	}{
		{name: "nothing under .github", changed: []string{"internal/x.go", "docs/.github/x.yml", ".githubx/y.yml", ".github.yml"}},
		{name: "no change at all"},
		{name: "a workflow", changed: []string{"internal/x.go", ".github/workflows/evals.yml"}, want: ".github/workflows/evals.yml"},
		{name: "a workflow, CI bead", labels: []string{beadtype.AreaCI}, changed: []string{".github/workflows/evals.yml"}},
		{name: "a workflow, another area", labels: []string{"area:cli"}, changed: []string{".github/workflows/evals.yml"}, want: ".github/workflows/evals.yml"},
		{name: "a workflow, CI among the bead's areas", labels: []string{"area:cli", beadtype.AreaCI}, changed: []string{".github/workflows/evals.yml"}},
		{name: "anything under .github", changed: []string{".github/actions/setup/action.yml", ".github/dependabot.yml"}, want: ".github/actions/setup/action.yml, .github/dependabot.yml"},
		{name: ".github itself, replaced by a file or a link", changed: []string{".github"}, want: ".github"},
		{name: "a quoted name", changed: []string{".github/workflows/\"é\".yml"}, want: ".github/workflows/\"é\".yml"},
		{name: "more files than the question lists", changed: many, want: strings.Join(many[:10], ", ") + " and 2 more"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &beadtype.Bead{Labels: append([]string{beadtype.StageImplement}, c.labels...)}
			hold := PushHold(b, c.changed)
			act, handoff := DecideImplement(b, contract.Implement{Outcome: "done", Summary: "did it"}, c.changed)
			if c.want == "" {
				if hold != nil {
					t.Fatalf("held: %+v", hold)
				}
				if want := (Move{From: beadtype.StageImplement, To: beadtype.StageCI}); act != want || handoff != "did it" {
					t.Errorf("done = %#v, %q; want the move to CI", act, handoff)
				}
				return
			}
			if hold == nil {
				t.Fatal("not held")
			}
			q := hold.Question
			if !strings.HasSuffix(hold.Handoff, ": "+c.want) || !strings.Contains(q.Ask, "The files: "+c.want+".") {
				t.Errorf("handoff %q and ask %q do not name %q", hold.Handoff, q.Ask, c.want)
			}
			if len(q.Proposal) > 240 {
				t.Errorf("proposal is %d characters", len(q.Proposal))
			}
			if o, ok := q.Choice(q.Pick); !ok || o.Lead != "" {
				t.Errorf("the pick %q is %+v, want an option that needs nothing of the lead", q.Pick, o)
			}
			if !reflect.DeepEqual(act, Action(*hold)) || handoff != hold.Handoff {
				t.Errorf("done = %#v, %q; want the hold", act, handoff)
			}
			// Only a result that hands the branch on is held.
			for _, o := range []contract.Implement{{Outcome: "flaky"}, {Outcome: contract.OutcomeAdvanced, Advanced: "hard"}} {
				if act, _ := DecideImplement(b, o, c.changed); reflect.DeepEqual(act, Action(*hold)) {
					t.Errorf("%s was held", o.Outcome)
				}
			}
		})
	}
}
