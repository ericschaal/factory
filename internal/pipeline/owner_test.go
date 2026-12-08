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
			if got.V != StateVersion || len(got.Planning) != 0 || got.Answer != "" || got.ReplanFailed != "" || got.PlanRounds != 0 {
				t.Errorf("parked state %+v", got)
			}
			if Owner(&b, got) != OwnerParked {
				t.Errorf("owner %q, want parked", Owner(&b, got))
			}
		})
	}
}

func TestStaleParked(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	at14d := now.Add(-StaleParkedFor)
	asking := State{Planning: []contract.Question{{Ask: "?"}}}
	failed := State{ReplanFailed: "no plan"}
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		s    State
		want bool
	}{
		{"deferred, untouched 14 days", beadtype.Bead{Status: "deferred", UpdatedAt: at14d}, State{}, true},
		{"deferred, untouched 15 days", beadtype.Bead{Status: "deferred", UpdatedAt: at14d.Add(-24 * time.Hour)}, State{}, true},
		{"deferred, set-aside, untouched 14 days", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.SetAside}, UpdatedAt: at14d}, State{}, true},
		{"deferred, 1 second under 14 days", beadtype.Bead{Status: "deferred", UpdatedAt: at14d.Add(time.Second)}, State{}, false},
		{"deferred, updated today", beadtype.Bead{Status: "deferred", UpdatedAt: now.Add(-time.Hour)}, State{}, false},
		{"deferred, zero UpdatedAt", beadtype.Bead{Status: "deferred"}, State{}, false},
		{"deferred, already drop-requested", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.DropRequested}, UpdatedAt: at14d}, State{}, false},
		{"deferred, with the planner", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.Replan}, UpdatedAt: at14d}, State{}, false},
		{"deferred, ready", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.Ready}, UpdatedAt: at14d}, State{}, false},
		{"deferred, needs-human", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.NeedsHuman}, UpdatedAt: at14d}, State{}, false},
		{"deferred, planner asking questions", beadtype.Bead{Status: "deferred", UpdatedAt: at14d}, asking, false},
		{"deferred, replan failed", beadtype.Bead{Status: "deferred", UpdatedAt: at14d}, failed, false},
		{"deferred, held by assignee", beadtype.Bead{Status: "deferred", Assignee: "eric", UpdatedAt: at14d}, State{}, false},
		{"deferred, selected", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.StageImplement}, UpdatedAt: at14d}, State{}, false},
		{"deferred, epic", beadtype.Bead{Status: "deferred", Type: "epic", UpdatedAt: at14d}, State{}, false},
		{"open, untouched 20 days", beadtype.Bead{Status: "open", UpdatedAt: now.Add(-20 * 24 * time.Hour)}, State{}, false},
		{"blocked, untouched 20 days", beadtype.Bead{Status: "blocked", UpdatedAt: now.Add(-20 * 24 * time.Hour)}, State{}, false},
		{"closed, untouched 20 days", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-20 * 24 * time.Hour)}, State{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := StaleParked(&tt.b, tt.s, now); got != tt.want {
				t.Errorf("StaleParked = %v, want %v", got, tt.want)
			}
		})
	}
}
