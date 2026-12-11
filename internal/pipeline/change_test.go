package pipeline

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestStaleLabels(t *testing.T) {
	risks := append(beadtype.RiskLabels(), coveredLabels()...)
	cases := []struct {
		name   string
		labels []string
		want   []string
	}{
		{"none set: all stale", nil, append([]string{"size:s", "size:m", beadtype.TierAdvanced}, risks...)},
		{"size:s kept", []string{"size:s"}, append([]string{"size:m", beadtype.TierAdvanced}, risks...)},
		{"size:m and tier kept", []string{"size:m", beadtype.TierAdvanced}, append([]string{"size:s"}, risks...)},
		{"risk kept", []string{"size:s", beadtype.RiskLabel("design"), beadtype.RiskLabel("ci-workflows")},
			slices.DeleteFunc(append([]string{"size:m", beadtype.TierAdvanced}, risks...), func(l string) bool {
				return l == beadtype.RiskLabel("design") || l == beadtype.AllowWorkflows
			})},
		{"covered kept", []string{"size:s", "goal:sound-code", beadtype.RiskLabel("design"), beadtype.CoveredLabel("design")},
			slices.DeleteFunc(append([]string{"size:m", beadtype.TierAdvanced}, risks...), func(l string) bool {
				return l == beadtype.RiskLabel("design") || l == beadtype.CoveredLabel("design")
			})},
		{"other labels ignored", []string{"area:cli", beadtype.Ready, "size:s"}, append([]string{"size:m", beadtype.TierAdvanced}, risks...)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := StaleLabels(&beadtype.Bead{}, c.labels); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestChange(t *testing.T) {
	adopt := beadtype.AdoptLabel("feat/x")
	cases := []struct {
		name       string
		status     string
		labels     []string
		ready      bool
		add        []string
		wantStatus string
		wantRemove []string
	}{
		{"open, not ready", beadtype.StatusOpen, []string{"area:cli"}, false, nil, "", nil},
		{"open made ready stays open", beadtype.StatusOpen, nil, true, []string{beadtype.Ready}, "", nil},
		{"deferred made ready reopens", beadtype.StatusDeferred, nil, true, []string{beadtype.Ready}, beadtype.StatusOpen, nil},
		{"deferred not made ready stays", beadtype.StatusDeferred, nil, false, nil, "", nil},
		{"replan removed", beadtype.StatusOpen, []string{beadtype.Replan}, false, nil, "", []string{beadtype.Replan}},
		{"old ready removed", beadtype.StatusOpen, []string{beadtype.Ready}, false, nil, "", []string{beadtype.Ready}},
		{"ready the plan adds kept", beadtype.StatusOpen, []string{beadtype.Ready}, true, []string{beadtype.Ready}, "", nil},
		{"old adopt removed", beadtype.StatusOpen, []string{beadtype.Ready, adopt}, true, []string{beadtype.Ready}, "", []string{adopt}},
		{"adopt the plan adds kept", beadtype.StatusOpen, []string{beadtype.Ready, adopt}, true, []string{beadtype.Ready, adopt}, "", nil},
		{"adopt of another branch removed", beadtype.StatusOpen, []string{adopt}, true, []string{beadtype.Ready, beadtype.AdoptLabel("feat/y")}, "", []string{adopt}},
		{"replan and gate removed", beadtype.StatusDeferred, []string{beadtype.Ready, beadtype.Replan, adopt}, false, nil, "",
			[]string{beadtype.Replan, beadtype.Ready, adopt}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := &beadtype.Bead{ID: "b", Status: c.status, Labels: c.labels}
			status, remove, respec := Change(cur, cur, c.ready, c.add)
			if status != c.wantStatus || !slices.Equal(remove, c.wantRemove) || respec != nil {
				t.Errorf("got %q %v %v, want %q %v and no respec", status, remove, respec, c.wantStatus, c.wantRemove)
			}
		})
	}
}

// A change that rewrites the spec of a shaped, approved bead also takes off
// Refined and the approvals, and says so.
func TestChangeRespec(t *testing.T) {
	cur := &beadtype.Bead{ID: "b", Status: beadtype.StatusOpen, Title: "t", Design: "d",
		Labels: []string{beadtype.Ready, Refined, beadtype.RiskLabel("design"), beadtype.ApprovedLabel("design")}}
	next := &beadtype.Bead{Title: "t", Design: "d2", Labels: []string{beadtype.RiskLabel("design")}}
	_, remove, respec := Change(cur, next, true, []string{beadtype.Ready})
	want := []string{Refined, beadtype.ApprovedLabel("design")}
	if !slices.Equal(remove, want) || !slices.Equal(respec, want) {
		t.Errorf("got remove %v respec %v, want %v", remove, respec, want)
	}
}

func TestRespec(t *testing.T) {
	approved := beadtype.ApprovedLabel("design")
	cur := beadtype.Bead{Title: "t", Description: "why", Design: "x.go", AcceptanceCriteria: "- [ ] it works\n", Priority: 2,
		Labels: []string{beadtype.Ready, Refined, "size:s", "area:cli", beadtype.RiskLabel("design"), approved, beadtype.ApprovedLabel("security")}}
	shaped := []string{Refined, beadtype.ApprovedLabel("security"), approved} // in the order of beadtype.Risks
	cases := []struct {
		name string
		cur  func(*beadtype.Bead)
		next func(*beadtype.Bead)
		want []string
	}{
		{"nothing changed", nil, nil, nil},
		{"priority only", nil, func(b *beadtype.Bead) { b.Priority = 0 }, nil},
		{"area only", nil, func(b *beadtype.Bead) { b.Labels = []string{"size:s", "area:web", beadtype.RiskLabel("design")} }, nil},
		{"gate and tier only", nil, func(b *beadtype.Bead) {
			b.Labels = []string{"size:s", beadtype.TierAdvanced, beadtype.RiskLabel("design")}
		}, nil},
		{"trailing space only", nil, func(b *beadtype.Bead) { b.AcceptanceCriteria = "- [ ] it works" }, nil},
		{"title", nil, func(b *beadtype.Bead) { b.Title = "t2" }, shaped},
		{"description", nil, func(b *beadtype.Bead) { b.Description = "why not" }, shaped},
		{"design", nil, func(b *beadtype.Bead) { b.Design = "y.go" }, shaped},
		{"acceptance criteria", nil, func(b *beadtype.Bead) { b.AcceptanceCriteria = "- [ ] it works\n- [ ] it says why\n" }, shaped},
		{"size", nil, func(b *beadtype.Bead) { b.Labels = []string{"size:m", beadtype.RiskLabel("design")} }, shaped},
		{"risk added", nil, func(b *beadtype.Bead) {
			b.Labels = []string{"size:s", beadtype.RiskLabel("design"), beadtype.RiskLabel("security")}
		}, shaped},
		{"risk dropped", nil, func(b *beadtype.Bead) { b.Labels = []string{"size:s"} }, shaped},
		{"not shaped: nothing to take off", func(b *beadtype.Bead) { b.Labels = []string{beadtype.Ready, "size:s", beadtype.RiskLabel("design")} },
			func(b *beadtype.Bead) { b.Design = "y.go" }, nil},
		{"shaped, no approval", func(b *beadtype.Bead) { b.Labels = []string{beadtype.Ready, Refined, "size:s"} },
			func(b *beadtype.Bead) { b.Design = "y.go"; b.Labels = []string{"size:s"} }, []string{Refined}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := cur
			before.Labels = slices.Clone(cur.Labels)
			if c.cur != nil {
				c.cur(&before)
			}
			// The plan's labels: size, tier, area and risks, no gate.
			next := before
			next.Labels = slices.DeleteFunc(slices.Clone(before.Labels), func(l string) bool {
				return l == beadtype.Ready || l == Refined || strings.HasPrefix(l, "approved:")
			})
			if c.next != nil {
				c.next(&next)
			}
			if got := Respec(&before, &next); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// A plan that makes a bead ready takes it out of Later, unless the lead set
// it aside.
func TestChangeLeavesSetAsideInLater(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		want   string
	}{
		{"deferred by refinement", nil, beadtype.StatusOpen},
		{"set aside by the lead", []string{beadtype.SetAside}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cur := beadtype.Bead{Status: beadtype.StatusDeferred, Labels: tc.labels}
			if status, _, _ := Change(&cur, &cur, true, []string{beadtype.Ready}); status != tc.want {
				t.Errorf("status = %q, want %q", status, tc.want)
			}
		})
	}
}
