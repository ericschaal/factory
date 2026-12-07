package pipeline

import (
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestDispatchable(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"selected", beadtype.Bead{Labels: []string{beadtype.StageImplement}}, true},
		{"in review", beadtype.Bead{Labels: []string{beadtype.StageReview}}, true},
		{"backlog", beadtype.Bead{}, false},
		{"ready backlog bead", beadtype.Bead{Labels: []string{beadtype.Ready}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Dispatchable(&tt.b); got != tt.want {
				t.Errorf("Dispatchable = %v, want %v", got, tt.want)
			}
		})
	}
}

// readyBead is a ready Backlog bead that meets the bar, changed by edit.
func readyBead(edit func(*beadtype.Bead)) beadtype.Bead {
	b := beadtype.Bead{ID: "c-1", Type: "task", Status: "open", Labels: []string{beadtype.Ready, "size:s"},
		Description: "why", AcceptanceCriteria: "- [ ] it works", Design: "x.go. Out of scope: y."}
	if edit != nil {
		edit(&b)
	}
	return b
}

func TestSelectable(t *testing.T) {
	for _, tt := range []struct {
		name  string
		b     beadtype.Bead
		stage string
		err   string
	}{
		{"ready", readyBead(nil), beadtype.StageImplement, ""},
		{"deferred and ready", readyBead(func(b *beadtype.Bead) { b.Status = "deferred" }), beadtype.StageImplement, ""},
		{"adopts a branch", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.AdoptLabel("feat/x")) }), beadtype.StageCI, ""},
		{"not ready", readyBead(func(b *beadtype.Bead) { b.Labels = []string{"size:s"} }), "", "not ready"},
		{"selected already", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.StageImplement) }), "", "already selected"},
		{"epic", readyBead(func(b *beadtype.Bead) { b.Type = "epic" }), "", "epic"},
		{"closed", readyBead(func(b *beadtype.Bead) { b.Status = "closed" }), "", "it is closed"},
		{"held", readyBead(func(b *beadtype.Bead) { b.Assignee = "run-1" }), "", "run-1 holds it"},
		{"waits for an answer", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.NeedsHuman) }), "", "answer"},
		{"being dropped", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.DropRequested) }), "", "dropped"},
		{"with the planner", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.Replan) }), "", "replanning"},
		{"criteria edited away", readyBead(func(b *beadtype.Bead) { b.AcceptanceCriteria = " " }), "", "no acceptance criteria"},
		{"scope edited away", readyBead(func(b *beadtype.Bead) { b.Design = "x.go" }), "", "out of scope"},
		{"no size", readyBead(func(b *beadtype.Bead) { b.Labels = []string{beadtype.Ready} }), "", "no size"},
		{"bug without steps", readyBead(func(b *beadtype.Bead) { b.Type = "bug" }), "", "Steps to Reproduce"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stage, err := Selectable(&tt.b)
			if stage != tt.stage {
				t.Errorf("stage = %q, want %q", stage, tt.stage)
			}
			if (err == nil) != (tt.err == "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("err = %v, want one saying %q", err, tt.err)
			}
		})
	}
}

func TestReadyBeadIsNotUnplanned(t *testing.T) {
	if b := readyBead(nil); Unplanned(&b) {
		t.Error("a ready bead waits for the lead's select, not for planning")
	}
}
