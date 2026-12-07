package pipeline

import (
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestOwner(t *testing.T) {
	asking := State{Planning: []contract.Question{{Ask: "?"}}}
	failed := State{ReplanFailed: "no plan"}
	for _, tt := range []struct {
		name     string
		b        beadtype.Bead
		s        State
		owner    string
		sendable bool
	}{
		{"unplanned", beadtype.Bead{Status: "open"}, State{}, OwnerLead, true},
		{"parked", beadtype.Bead{Status: "deferred"}, State{}, OwnerParked, true},
		{"parked by the lead", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.SetAside}}, State{}, OwnerParked, false},
		{"taken back from the planner", beadtype.Bead{Status: "open", Labels: []string{beadtype.SetAside}}, State{}, OwnerLead, false},
		{"asks the lead", beadtype.Bead{Status: "open"}, asking, OwnerLead, false},
		{"asks the lead, deferred", beadtype.Bead{Status: "deferred"}, asking, OwnerLead, false},
		{"planning failed", beadtype.Bead{Status: "open"}, failed, OwnerLead, false},
		{"escalated", beadtype.Bead{Status: "blocked", Labels: []string{beadtype.NeedsHuman}}, State{}, OwnerLead, false},
		{"with the planner", beadtype.Bead{Status: "open", Labels: []string{beadtype.Replan}}, asking, OwnerPlanner, false},
		{"ready", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready}}, State{}, OwnerReady, false},
		{"ready, deferred", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.Ready}}, State{}, OwnerReady, false},
		{"epic", beadtype.Bead{Status: "open", Type: "epic"}, State{}, OwnerNone, false},
		{"selected", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement, beadtype.Ready}}, State{}, OwnerNone, false},
		{"held", beadtype.Bead{Status: "open", Assignee: "eric"}, State{}, OwnerNone, false},
		{"closed", beadtype.Bead{Status: "closed"}, State{}, OwnerNone, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Owner(&tt.b, tt.s); got != tt.owner {
				t.Errorf("Owner = %q, want %q", got, tt.owner)
			}
			if got := Sendable(&tt.b, tt.s); got != tt.sendable {
				t.Errorf("Sendable = %v, want %v", got, tt.sendable)
			}
		})
	}
}

func TestNextReplan(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 7, h, 0, 0, 0, time.UTC) }
	lead := beadtype.Bead{ID: "lead", UpdatedAt: at(3)}
	older := beadtype.Bead{ID: "older", UpdatedAt: at(2)}
	sent := beadtype.Bead{ID: "sent", UpdatedAt: at(1), Labels: []string{RefineSent}}
	cases := []struct {
		name    string
		waiting []beadtype.Bead
		want    string
	}{
		{"the oldest first", []beadtype.Bead{lead, older}, "older"},
		{"the lead's before refinement's", []beadtype.Bead{sent, lead}, "lead"},
		{"refinement's alone", []beadtype.Bead{sent}, "sent"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := NextReplan(c.waiting).ID; got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestParked(t *testing.T) {
	b := beadtype.Bead{ID: "p", Type: "task", Status: "deferred", Labels: []string{beadtype.SetAside}}
	for name, s := range map[string]State{
		"no state yet": {},
		"asking":       {V: StateVersion, Planning: []contract.Question{{Ask: "?"}}, Answer: "B", PlanRounds: 1},
		"failed":       {V: StateVersion, ReplanFailed: "no plan"},
	} {
		t.Run(name, func(t *testing.T) {
			got := Parked(s)
			if got.V != StateVersion || len(got.Planning) != 0 || got.Answer != "" || got.ReplanFailed != "" || got.PlanRounds != s.PlanRounds {
				t.Errorf("parked state %+v", got)
			}
			if Owner(&b, got) != OwnerParked {
				t.Errorf("owner %q, want parked", Owner(&b, got))
			}
		})
	}
}
