package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// draft is a bead conversation c filed (filed) or groomed, waiting for go.
func draft(c string, filed bool, labels ...string) beadtype.Bead {
	b := beadtype.Bead{ID: "d-1", Status: "open", Labels: append([]string{beadtype.Draft, beadtype.DraftOf(c), beadtype.DraftTo(beadtype.StageImplement)}, labels...)}
	if filed {
		b.Labels = append(b.Labels, beadtype.DraftFiled)
	}
	return b
}

func TestDispatchable(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"queued", beadtype.Bead{Labels: []string{beadtype.StageImplement}}, true},
		{"in review", beadtype.Bead{Labels: []string{beadtype.StageReview}}, true},
		{"no stage", beadtype.Bead{}, false},
		{"draft", draft("c1", true), false},
		{"draft that somehow has a stage", draft("c1", true, beadtype.StageImplement), false},
		{"filed not ready, somehow with a stage", func() beadtype.Bead {
			b := filedNotReady("c1")
			b.Labels = append(b.Labels, beadtype.StageImplement)
			return b
		}(), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Dispatchable(&tt.b); got != tt.want {
				t.Errorf("Dispatchable = %v, want %v", got, tt.want)
			}
		})
	}
}

// filedNotReady is a bead conversation c filed not ready.
func filedNotReady(c string) beadtype.Bead {
	return beadtype.Bead{ID: "n-1", Status: "open", Labels: []string{beadtype.DraftOf(c), beadtype.DraftFiled}}
}

func TestSettleDraft(t *testing.T) {
	held := draft("c1", true)
	held.Assignee = "run-1"
	closed := draft("c1", true)
	closed.Status = "closed"
	for _, tt := range []struct {
		name    string
		b       beadtype.Bead
		conv    string
		goAhead bool
		want    Settle
	}{
		{"go queues a filed draft", draft("c1", true), "c1", true, SettleQueue},
		{"go queues a groomed draft", draft("c1", false), "c1", true, SettleQueue},
		{"no deletes a filed draft", draft("c1", true), "c1", false, SettleDelete},
		{"no only unmarks a bead that existed before", draft("c1", false), "c1", false, SettleUnmark},
		{"no deletes a bead filed not ready", filedNotReady("c1"), "c1", false, SettleDelete},
		{"go keeps a bead filed not ready", filedNotReady("c1"), "c1", true, SettleUnmark},
		{"another conversation's bead filed not ready", filedNotReady("c2"), "c1", false, SettleSkip},
		{"another conversation's draft", draft("c2", true), "c1", true, SettleSkip},
		{"another conversation's draft is never deleted", draft("c2", true), "c1", false, SettleSkip},
		{"queued work is not a draft", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, "c1", false, SettleSkip},
		{"a queued draft is queued once", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, "c1", true, SettleSkip},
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
	d, n := draft("c1", true), filedNotReady("c1")
	if Unplanned(&d) || Unplanned(&n) {
		t.Error("a bead a conversation holds waits for the lead's answer, not for planning")
	}
}

func TestDraftGate(t *testing.T) {
	staged := beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}
	own, groomedHere, theirs := draft("c1", true), draft("c1", false), draft("c2", true)
	notReady := filedNotReady("c1")
	for _, tt := range []struct {
		name     string
		conv     string
		existing *beadtype.Bead
		draftOf  string
		filed    bool
	}{
		{"new, by hand", "", nil, "", true},
		{"groomed, by hand", "", &beadtype.Bead{Status: "open"}, "", false},
		{"new in a conversation", "c1", nil, "c1", true},
		{"existing in a conversation", "c1", &beadtype.Bead{Status: "open"}, "c1", false},
		{"queued work stays queued", "c1", &staged, "", false},
		{"its own draft groomed again", "c1", &own, "c1", true},
		{"a bead it groomed, groomed again", "c1", &groomedHere, "c1", false},
		{"another conversation's filed draft", "c1", &theirs, "c1", false},
		{"filed not ready, then groomed ready", "c1", &notReady, "c1", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			draftOf, filed := DraftGate(tt.conv, tt.existing)
			if draftOf != tt.draftOf || filed != tt.filed {
				t.Errorf("DraftGate = %q, %v, want %q, %v", draftOf, filed, tt.draftOf, tt.filed)
			}
		})
	}
}

func TestReadAnswer(t *testing.T) {
	for _, tt := range []struct {
		line string
		want Answer
	}{
		{"go\n", Go},
		{"  GO \n", Go},
		{"go", Go}, // end of input after the word
		{"", NoAnswer},
		{"\n", NoAnswer},
		{"no\n", Discard},
		{"go ahead\n", Discard},
	} {
		t.Run(tt.line, func(t *testing.T) {
			if got := ReadAnswer(tt.line); got != tt.want {
				t.Errorf("ReadAnswer(%q) = %v, want %v", tt.line, got, tt.want)
			}
		})
	}
}
