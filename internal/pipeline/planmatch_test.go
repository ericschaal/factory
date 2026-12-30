package pipeline

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// planMatchFingerprint is the fingerprint released builds stored for
// planMatchFixture, so a bead they filed keeps matching.
const planMatchFingerprint = "dd2d759cd47787ed1dcff9365bec1a3d6870ede294a1bbdd126e1cb787eeac9b"

func planMatchFixture() contract.Plan {
	return contract.Plan{Notes: "checked", Beads: []contract.PlannedBead{
		{Key: "a", Title: "First task", Type: "task"},
		{Key: "b", Title: "Second task", Type: "task", Deps: []string{"a"}},
	}}
}

// filedBead is a bead as an earlier submission stored it: item is the raw
// string under PlanItemMetadata, "" for none.
func filedBead(id, title, status, item string, labels ...string) beadtype.Bead {
	b := beadtype.Bead{ID: id, Title: title, Status: status, Labels: labels}
	if item != "" {
		b.Metadata = map[string]json.RawMessage{"factory.plan-item": json.RawMessage(strconv.Quote(item))}
	}
	return b
}

func TestMatchPlan(t *testing.T) {
	const fp = planMatchFingerprint
	changeOnly := contract.Plan{Beads: []contract.PlannedBead{{Key: "a", ID: "s-1", Title: "First task"}}}
	for _, test := range []struct {
		name  string
		plan  contract.Plan
		beads []beadtype.Bead
		// replanning is the bead the active replan may change.
		replanning string

		wantErr       string            // MatchPlan's error
		wantFiled     map[string]string // plan key → bead id
		wantTitles    []string          // byTitle's keys, sorted
		wantCollision string            // Collision's error
		wantReplan    []string          // ids Existing marks Replanning, sorted
	}{
		{name: "fresh plan", plan: planMatchFixture(),
			beads:      []beadtype.Bead{filedBead("s-9", "Unrelated", beadtype.StatusOpen, "")},
			wantTitles: []string{"unrelated"}},
		{name: "partially filed plan", plan: planMatchFixture(),
			beads:     []beadtype.Bead{filedBead("s-1", "First task", beadtype.StatusOpen, fp+":a")},
			wantFiled: map[string]string{"a": "s-1"}},
		{name: "fully filed plan", plan: planMatchFixture(),
			beads: []beadtype.Bead{
				filedBead("s-1", "First task", beadtype.StatusOpen, fp+":a"),
				filedBead("s-2", "Second task", beadtype.StatusOpen, fp+":b"),
			},
			wantFiled: map[string]string{"a": "s-1", "b": "s-2"}},
		{name: "filed item since closed", plan: planMatchFixture(),
			beads:     []beadtype.Bead{filedBead("s-1", "First task", beadtype.StatusClosed, fp+":a")},
			wantFiled: map[string]string{"a": "s-1"}},
		{name: "duplicate key mapping", plan: planMatchFixture(),
			beads: []beadtype.Bead{
				filedBead("s-1", "First task", beadtype.StatusOpen, fp+":a"),
				filedBead("s-2", "First task", beadtype.StatusOpen, fp+":a"),
			},
			wantErr: `plan item "a" already maps to both s-1 and s-2`},
		{name: "another plan's item", plan: planMatchFixture(),
			beads:         []beadtype.Bead{filedBead("s-1", "First task", beadtype.StatusOpen, "0123:a")},
			wantTitles:    []string{"first task"},
			wantCollision: `"First task" is already filed as s-1; change it (set id) instead of filing it again`},
		{name: "normalized open title collision", plan: planMatchFixture(),
			beads:         []beadtype.Bead{filedBead("s-7", "  SECOND Task ", beadtype.StatusInProgress, "")},
			wantTitles:    []string{"second task"},
			wantCollision: `"Second task" is already filed as s-7; change it (set id) instead of filing it again`},
		{name: "collision beside a filed item", plan: planMatchFixture(),
			beads: []beadtype.Bead{
				filedBead("s-1", "First task", beadtype.StatusOpen, fp+":a"),
				filedBead("s-7", "second task", beadtype.StatusOpen, ""),
			},
			wantFiled:     map[string]string{"a": "s-1"},
			wantTitles:    []string{"second task"},
			wantCollision: `"Second task" is already filed as s-7; change it (set id) instead of filing it again`},
		{name: "closed title", plan: planMatchFixture(),
			beads: []beadtype.Bead{filedBead("s-7", "First task", beadtype.StatusClosed, "")}},
		{name: "change of an existing bead", plan: changeOnly,
			beads:      []beadtype.Bead{filedBead("s-1", "First task", beadtype.StatusOpen, "")},
			wantTitles: []string{"first task"}},
		{name: "another bead's replan", plan: changeOnly,
			beads: []beadtype.Bead{
				filedBead("s-1", "First task", beadtype.StatusOpen, "", beadtype.Replan),
				filedBead("s-2", "Other", beadtype.StatusOpen, "", beadtype.Replan),
			},
			wantTitles: []string{"first task", "other"}, wantReplan: []string{"s-1", "s-2"}},
		{name: "active replan's bead", plan: changeOnly, replanning: "s-1",
			beads: []beadtype.Bead{
				filedBead("s-1", "First task", beadtype.StatusOpen, "", beadtype.Replan),
				filedBead("s-2", "Other", beadtype.StatusOpen, "", beadtype.Replan),
			},
			wantTitles: []string{"first task", "other"}, wantReplan: []string{"s-2"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, err := MatchPlan(test.plan, test.beads)
			if test.wantErr != "" {
				if err == nil || err.Error() != test.wantErr {
					t.Fatalf("MatchPlan() error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("MatchPlan() error = %v", err)
			}
			if !maps.Equal(m.Filed, test.wantFiled) {
				t.Errorf("Filed = %v, want %v", m.Filed, test.wantFiled)
			}
			byID, byTitle := m.Existing(test.replanning)
			if len(byID) != len(test.beads) {
				t.Errorf("byID has %d beads, want %d", len(byID), len(test.beads))
			}
			if got := slices.Sorted(maps.Keys(byTitle)); !slices.Equal(got, test.wantTitles) {
				t.Errorf("byTitle keys = %q, want %q", got, test.wantTitles)
			}
			var replan []string
			for id, e := range byID {
				if e.Replanning {
					replan = append(replan, id)
				}
			}
			slices.Sort(replan)
			if !slices.Equal(replan, test.wantReplan) {
				t.Errorf("Replanning = %v, want %v", replan, test.wantReplan)
			}
			collision := ""
			if err := m.Collision(); err != nil {
				collision = err.Error()
			}
			if collision != test.wantCollision {
				t.Errorf("Collision() = %q, want %q", collision, test.wantCollision)
			}
		})
	}
}

func TestMatchPlanKeepsStoredIdentity(t *testing.T) {
	m, err := MatchPlan(planMatchFixture(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.Fingerprint != planMatchFingerprint {
		t.Errorf("Fingerprint = %s, want %s", m.Fingerprint, planMatchFingerprint)
	}
	if got, want := string(m.ItemMetadata("b")), `"`+planMatchFingerprint+`:b"`; got != want {
		t.Errorf("ItemMetadata(b) = %s, want %s", got, want)
	}
	if PlanItemMetadata != "factory.plan-item" {
		t.Errorf("PlanItemMetadata = %q, want factory.plan-item", PlanItemMetadata)
	}
	changed := planMatchFixture()
	changed.Beads[0].Description = "Different work"
	if m, err = MatchPlan(changed, nil); err != nil || m.Fingerprint == planMatchFingerprint {
		t.Errorf("changed plan: fingerprint = %s, err = %v, want another fingerprint", m.Fingerprint, err)
	}
}
