package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads"
)

// draft is a bead conversation c filed (filed) or groomed, waiting for go.
func draft(c string, filed bool, labels ...string) beads.Bead {
	b := beads.Bead{ID: "d-1", Status: "open", Labels: append([]string{beads.Draft, beads.DraftOf(c), beads.DraftTo(beads.StageImplement)}, labels...)}
	if filed {
		b.Labels = append(b.Labels, beads.DraftFiled)
	}
	return b
}

func TestInPipeline(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    beads.Bead
		want bool
	}{
		{"queued", beads.Bead{Labels: []string{beads.StageImplement}}, true},
		{"in review", beads.Bead{Labels: []string{beads.StageReview}}, true},
		{"no stage", beads.Bead{}, false},
		{"draft", draft("c1", true), false},
		{"draft that somehow has a stage", draft("c1", true, beads.StageImplement), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := InPipeline(&tt.b); got != tt.want {
				t.Errorf("InPipeline = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSettleDraft(t *testing.T) {
	held := draft("c1", true)
	held.Assignee = "run-1"
	closed := draft("c1", true)
	closed.Status = "closed"
	for _, tt := range []struct {
		name    string
		b       beads.Bead
		conv    string
		goAhead bool
		want    Settle
	}{
		{"go queues a filed draft", draft("c1", true), "c1", true, SettleQueue},
		{"go queues a groomed draft", draft("c1", false), "c1", true, SettleQueue},
		{"no deletes a filed draft", draft("c1", true), "c1", false, SettleDelete},
		{"no only unmarks a bead that existed before", draft("c1", false), "c1", false, SettleUnmark},
		{"another conversation's draft", draft("c2", true), "c1", true, SettleSkip},
		{"another conversation's draft is never deleted", draft("c2", true), "c1", false, SettleSkip},
		{"queued work is not a draft", beads.Bead{Status: "open", Labels: []string{beads.StageImplement}}, "c1", false, SettleSkip},
		{"a queued draft is queued once", beads.Bead{Status: "open", Labels: []string{beads.StageImplement}}, "c1", true, SettleSkip},
		{"no conversation", draft("", true), "", true, SettleSkip},
		{"a run holds it", held, "c1", true, SettleSkip},
		{"closed", closed, "c1", false, SettleSkip},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := SettleDraft(&tt.b, tt.conv, tt.goAhead); got != tt.want {
				t.Errorf("SettleDraft = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDraftIsNotUnplanned(t *testing.T) {
	d := draft("c1", true)
	if Unplanned(&d) {
		t.Error("a draft waits for go, not for planning")
	}
}
