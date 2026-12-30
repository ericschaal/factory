package pipeline

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// PlanItemMetadata is the bead metadata key holding the plan item a bead was
// filed for: the plan's fingerprint, a colon, and the item's key.
const PlanItemMetadata = "factory.plan-item"

// NewPlanItem reports whether a plan item files a bead rather than changing
// one.
func NewPlanItem(b contract.PlannedBead) bool { return b.ID == "" }

// PlanMatch is how a submitted plan lines up with the beads that exist, so a
// plan submitted again after a partial filing continues instead of filing
// its beads twice.
type PlanMatch struct {
	// Fingerprint is shared by identical submissions of the plan; "" for a
	// plan that files nothing.
	Fingerprint string
	// Filed is the bead an identical earlier submission filed for each plan
	// key.
	Filed map[string]string

	plan contract.Plan
	all  []beadtype.Bead
}

// MatchPlan matches plan p against all the repo's beads. It fails when two
// beads claim the same item of the plan.
func MatchPlan(p contract.Plan, all []beadtype.Bead) (PlanMatch, error) {
	m := PlanMatch{Filed: map[string]string{}, plan: p, all: all}
	if !slices.ContainsFunc(p.Beads, NewPlanItem) {
		return m, nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return m, fmt.Errorf("fingerprint the plan: %w", err)
	}
	m.Fingerprint = fmt.Sprintf("%x", sha256.Sum256(raw))
	prefix := m.Fingerprint + ":"
	for _, b := range all {
		key, ok := strings.CutPrefix(b.MetadataString(PlanItemMetadata), prefix)
		if !ok {
			continue
		}
		if id, duplicate := m.Filed[key]; duplicate {
			return m, fmt.Errorf("plan item %q already maps to both %s and %s", key, id, b.ID)
		}
		m.Filed[key] = b.ID
	}
	return m, nil
}

// ItemMetadata is what a bead filed for plan key stores under
// PlanItemMetadata.
func (m PlanMatch) ItemMetadata(key string) json.RawMessage {
	return json.RawMessage(strconv.Quote(m.Fingerprint + ":" + key))
}

// refiles reports whether an earlier submission already filed pb's bead.
func (m PlanMatch) refiles(pb contract.PlannedBead) bool {
	return NewPlanItem(pb) && m.Filed[pb.Key] != ""
}

// openTitles indexes the beads that are not closed by normalized title.
func (m PlanMatch) openTitles() map[string]*beadtype.Bead {
	open := map[string]*beadtype.Bead{}
	for i := range m.all {
		if b := &m.all[i]; b.Status != beadtype.StatusClosed {
			open[planTitle(b.Title)] = b
		}
	}
	return open
}

// Existing indexes the beads for contract.Plan.Check. A title the plan's own
// earlier submission filed is left out of byTitle, so submitting it again is
// no collision. replanning is the bead the dispatcher's planner is
// replanning, which only that plan may change.
func (m PlanMatch) Existing(replanning string) (byID, byTitle map[string]contract.Existing) {
	existing := func(b *beadtype.Bead) contract.Existing {
		return contract.Existing{ID: b.ID, Title: b.Title, Status: b.Status, Stage: b.Stage(), Type: b.Type, Assignee: b.Assignee,
			Parent: b.Parent, Replanning: b.Has(beadtype.Replan) && b.ID != replanning}
	}
	byID, byTitle = map[string]contract.Existing{}, map[string]contract.Existing{}
	for i := range m.all {
		byID[m.all[i].ID] = existing(&m.all[i])
	}
	for title, b := range m.openTitles() {
		byTitle[title] = existing(b)
	}
	for _, pb := range m.plan.Beads {
		if m.refiles(pb) {
			delete(byTitle, planTitle(pb.Title))
		}
	}
	return byID, byTitle
}

// Collision is the error for a new plan item whose title an open bead
// already has, unless the plan's own earlier submission filed that item.
func (m PlanMatch) Collision() error {
	open := m.openTitles()
	for _, pb := range m.plan.Beads {
		if existing := open[planTitle(pb.Title)]; NewPlanItem(pb) && !m.refiles(pb) && existing != nil {
			return fmt.Errorf("%q is already filed as %s; change it (set id) instead of filing it again", pb.Title, existing.ID)
		}
	}
	return nil
}

func planTitle(title string) string { return strings.ToLower(strings.TrimSpace(title)) }
