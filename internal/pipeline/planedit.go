package pipeline

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// PlanEditPending keeps an existing bead out of the pipeline while its
// dependency edits and new spec are being written.
const PlanEditPending = "plan-edit-pending"

var errPlanEditPending = errors.New("it has a pending plan edit")

// PlanEdit is the replay record for an existing bead's spec and dependencies.
type PlanEdit struct {
	Spec         beadtype.Spec     `json:"spec"`
	Record       runrec.Write      `json:"record"`
	Before       string            `json:"before"`
	Dependencies map[string]string `json:"dependencies"`
	Targets      []string          `json:"targets"`
	Applied      int               `json:"applied"`
	Conflict     string            `json:"conflict,omitempty"`
}

// NewPlanEdit captures the spec and the dependency links it will change.
func NewPlanEdit(b *beadtype.Bead, spec beadtype.Spec, record runrec.Write) PlanEdit {
	before := dependencyTypes(b.Dependencies)
	var targets []string
	for _, id := range spec.Deps {
		if before[id] != "blocks" && !slices.Contains(targets, id) {
			targets = append(targets, id)
		}
	}
	return PlanEdit{Spec: spec, Record: record, Before: planEditHash(b), Dependencies: before, Targets: targets}
}

func planEditHash(b *beadtype.Bead) string {
	snapshot := *b
	snapshot.Labels = slices.DeleteFunc(slices.Clone(b.Labels), func(l string) bool { return l == PlanEditPending })
	return fmt.Sprintf("%s/%s/%s", Hash(&snapshot), b.Type, b.Parent)
}

func dependencyTypes(deps []beadtype.Dep) map[string]string {
	types := make(map[string]string, len(deps))
	for _, dep := range deps {
		types[dep.DependsOn] = dep.Type
	}
	return types
}

// Next checks that only this edit's recorded writes have happened. The next
// target may already block the bead if the write succeeded before its receipt
// was saved. It can also be absent after removing a link of another type.
func (e PlanEdit) Next(b *beadtype.Bead) (target string, written bool, err error) {
	if planEditHash(b) != e.Before {
		return "", false, fmt.Errorf("bead fields changed during the plan edit")
	}
	if e.Applied < 0 || e.Applied > len(e.Targets) {
		return "", false, fmt.Errorf("invalid plan edit progress")
	}
	want := maps.Clone(e.Dependencies)
	actual := dependencyTypes(b.Dependencies)
	for _, id := range e.Targets[:e.Applied] {
		want[id] = "blocks"
	}
	if e.Applied < len(e.Targets) {
		target = e.Targets[e.Applied]
		written = actual[target] == "blocks"
		if written || actual[target] == "" {
			delete(want, target)
			delete(actual, target)
		}
	}
	if !maps.Equal(want, actual) {
		return "", false, fmt.Errorf("dependencies changed during the plan edit")
	}
	return target, written, nil
}
