package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestPlanEditNext(t *testing.T) {
	old := beadtype.Bead{Title: "Old", Dependencies: []beadtype.Dep{{DependsOn: "first", Type: "related"}}}
	spec := beadtype.Spec{Title: "New", Deps: []string{"first", "second"}}
	block := beadtype.Dep{DependsOn: "first", Type: "blocks"}
	other := beadtype.Dep{DependsOn: "external", Type: "blocks"}
	for _, test := range []struct {
		name     string
		deps     []beadtype.Dep
		applied  int
		target   string
		written  bool
		conflict bool
	}{
		{name: "original link", deps: old.Dependencies, target: "first"},
		{name: "interrupted conversion", target: "first"},
		{name: "write succeeded without receipt", deps: []beadtype.Dep{block}, target: "first", written: true},
		{name: "advance after receipt", deps: []beadtype.Dep{block}, applied: 1, target: "second"},
		{name: "operator removed confirmed link", applied: 1, conflict: true},
		{name: "operator added another link", deps: []beadtype.Dep{block, other}, conflict: true},
		{name: "operator changed a later link", deps: []beadtype.Dep{block, {DependsOn: "second", Type: "blocks"}}, conflict: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			edit := NewPlanEdit(&old, spec, runrec.Write{})
			edit.Applied = test.applied
			current := old
			current.Labels, current.Dependencies = []string{PlanEditPending}, test.deps
			target, written, err := edit.Next(&current)
			if test.conflict && err == nil || !test.conflict && (err != nil || target != test.target || written != test.written) {
				t.Fatalf("Next = %q, %t, %v", target, written, err)
			}
		})
	}
}
