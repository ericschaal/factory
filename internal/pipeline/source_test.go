package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestSourceOfAndBacklogOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, actor, label string
		linked             bool
		want               beadtype.Source
		own                bool
	}{
		{"planned overrides legacy link", ActorRefine, beadtype.SourceLabel(beadtype.Planned), true, beadtype.Planned, false},
		{"refine", "", beadtype.SourceLabel(beadtype.Refine), false, beadtype.Refine, true},
		{"follow-up", "", beadtype.SourceLabel(beadtype.FollowUp), false, beadtype.FollowUp, true},
		{"retro", "", beadtype.SourceLabel(beadtype.Retro), false, beadtype.Retro, true},
		{"audit", "", beadtype.SourceLabel(beadtype.Audit), false, beadtype.Audit, true},
		{"by hand overrides legacy actor", ActorAudit, beadtype.SourceLabel(beadtype.ByHand), false, beadtype.ByHand, false},
		{"unknown label", ActorRetro, beadtype.SourceLabel("unknown"), false, "", false},
		{"old planned", ActorDispatcher, "", false, "", false},
		{"old refine", ActorRefine, "", false, beadtype.Refine, true},
		{"old retro actor", ActorRetro, "", false, beadtype.Retro, true},
		{"old retro label", "person", RetroLabel, false, beadtype.Retro, true},
		{"old audit actor", ActorAudit, "", false, beadtype.Audit, true},
		{"old audit label", "person", AuditLabel, false, beadtype.Audit, true},
		{"old link", "person", "", true, beadtype.FollowUp, true},
		{"old by hand", "person", "", false, beadtype.ByHand, false},
		{"no source", "", "", false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := beadtype.Bead{ID: "f-1", Status: beadtype.StatusOpen, CreatedBy: tc.actor}
			if tc.label != "" {
				b.Labels = []string{tc.label}
			}
			if tc.linked {
				b.Dependencies = []beadtype.Dep{{Type: "discovered-from", DependsOn: "f-2"}}
			}
			if got := SourceOf(&b); got != tc.want {
				t.Errorf("source %q, want %q", got, tc.want)
			}
			backlog := Backlog([]beadtype.Bead{b})
			if len(backlog) != 1 || backlog[0].Own != tc.own || backlog[0].Closable != tc.own {
				t.Errorf("backlog %+v, want own and closable %v", backlog, tc.own)
			}
		})
	}
}
