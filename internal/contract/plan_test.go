package contract

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func bead(key string, edit ...func(*PlannedBead)) PlannedBead {
	b := PlannedBead{Key: key, Title: "Do " + key, Type: "task", Description: "why", Criteria: []string{"it works"},
		Design: "x.go. Out of scope: y.", Size: "s", Priority: 2, Ready: true}
	for _, e := range edit {
		e(&b)
	}
	return b
}

func TestPlanOrderAndLabels(t *testing.T) {
	p := Plan{Beads: []PlannedBead{
		bead("c", func(b *PlannedBead) { b.Deps = []string{"b"}; b.Parent = "e" }),
		bead("b", func(b *PlannedBead) { b.Parent = "e"; b.Area = "ui" }),
		bead("e", func(b *PlannedBead) { b.Type, b.Size, b.Ready = "epic", "none", false }),
	}}
	var got []string
	for _, b := range p.Order() {
		got = append(got, b.Key)
	}
	if strings.Join(got, ",") != "e,b,c" {
		t.Errorf("order %v", got)
	}
	if l := p.Beads[1].Labels(); strings.Join(l, ",") != "size:s,area:ui" {
		t.Errorf("labels %v", l)
	}
	adv := bead("a", func(b *PlannedBead) { b.Advanced = true })
	if l := adv.Labels(); strings.Join(l, ",") != "size:s,tier:advanced" {
		t.Errorf("advanced labels %v", l)
	}
	risky := bead("r", func(b *PlannedBead) { b.Risks = []string{"ci-workflows", "stored-data"} })
	if l := risky.Labels(); strings.Join(l, ",") != "size:s,allow:github,risk:stored-data" {
		t.Errorf("risk labels %v", l)
	}
	if l := p.Beads[2].Labels(); len(l) != 0 {
		t.Errorf("epic labels %v", l)
	}
	if a := p.Beads[0].Acceptance(); a != "- [ ] it works\n" {
		t.Errorf("acceptance %q", a)
	}
}

// Filing never queues: a ready bead is marked ready (and with the branch
// it adopts when queued), and never gets a stage.
func TestPlanGate(t *testing.T) {
	ready, notReady := bead("a"), bead("n", func(b *PlannedBead) { b.Ready = false })
	for _, tt := range []struct {
		name  string
		b     PlannedBead
		adopt string
		want  []string
	}{
		{"ready", ready, "", []string{beadtype.Ready}},
		{"ready, adopting", ready, "x", []string{beadtype.Ready, beadtype.AdoptLabel("x")}},
		{"not ready", notReady, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.b.Gate(tt.adopt)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Gate = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPlanBody(t *testing.T) {
	q := Question{Proposal: "I'll use CSV.", Ask: "CSV or JSON?", Options: []Option{{Choice: "CSV"}, {Choice: "JSON"}}}
	b := bead("a", func(b *PlannedBead) {
		b.Description = "Export runs.\n\n## Open questions\n1. stale\n\n## Notes\nkeep"
		b.Questions = []Question{q}
	})
	want := "Export runs.\n\n## Notes\nkeep\n\n## Open questions\n\n1. CSV or JSON?\n   I'll use CSV.\n   A) CSV\n   B) JSON\n"
	if got := b.Body(); got != want {
		t.Errorf("body\n%q\nwant\n%q", got, want)
	}
	b.Questions = nil
	if got := b.Body(); got != "Export runs.\n\n## Notes\nkeep" {
		t.Errorf("body with no questions %q", got)
	}
}
