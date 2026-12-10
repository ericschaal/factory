package pipeline

import (
	"slices"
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

func TestGroom(t *testing.T) {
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
			status, remove := Groom(cur, c.ready, c.add)
			if status != c.wantStatus || !slices.Equal(remove, c.wantRemove) {
				t.Errorf("got %q %v, want %q %v", status, remove, c.wantStatus, c.wantRemove)
			}
		})
	}
}
