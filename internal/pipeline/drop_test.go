package pipeline

import (
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

func TestDropRequest(t *testing.T) {
	cases := []struct {
		name, status, assignee string
		live                   bool
		want                   DropStep
	}{
		{"open", "open", "", false, DropNow},
		{"blocked on the lead", "blocked", "", false, DropNow},
		{"deferred", "deferred", "", false, DropNow},
		{"a live run holds it", "in_progress", "factory-run-1", true, DropStopRun},
		{"a live run, claim cleared", "open", "", true, DropStopRun},
		{"a live run, assignee cleared", "in_progress", "", true, DropStopRun},
		{"a live run, another assignee", "in_progress", "eric", true, DropStopRun},
		{"a dead run holds it", "in_progress", "factory-run-1", false, DropWaitRun},
		{"in_progress, no assignee", "in_progress", "", false, DropWaitRun},
		{"open, assigned", "open", "eric", false, DropWaitRun},
		{"held by hand", "in_progress", "eric", false, DropWaitRun},
		{"closed", "closed", "", false, DropClosed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := bead("b", beadtype.StageMerge, beadtype.DropRequested)
			b.Status, b.Assignee = c.status, c.assignee
			if got := DropRequest(b, c.live); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestDropDependent(t *testing.T) {
	cases := []struct {
		name, status, assignee, stage string
		putBack                       bool
		want                          DependentStep
	}{
		{"queued", "open", "", beadtype.StageImplement, false, DependentUnready},
		{"queued again since put back", "open", "", beadtype.StageImplement, true, DependentUnready},
		{"put back", "open", "", "", true, DependentUnreadied},
		{"put back, claimed since", "in_progress", "factory-run-1", "", true, DependentLeave},
		{"put back, closed since", "closed", "", "", true, DependentSkip},
		{"claimed", "in_progress", "factory-run-1", beadtype.StageImplement, false, DependentLeave},
		{"held by hand", "in_progress", "eric", beadtype.StageImplement, false, DependentLeave},
		{"waiting on the lead", "blocked", "", beadtype.StageImplement, false, DependentLeave},
		{"deferred at implement", "deferred", "", beadtype.StageImplement, false, DependentLeave},
		{"in review", "open", "", beadtype.StageReview, false, DependentLeave},
		{"never staged", "open", "", "", false, DependentSkip},
		{"never staged, deferred", "deferred", "", "", false, DependentSkip},
		{"no stage, held by hand", "in_progress", "eric", "", false, DependentLeave},
		{"closed", "closed", "", beadtype.StageImplement, false, DependentSkip},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := bead("b", c.stage)
			b.Status, b.Assignee = c.status, c.assignee
			if got := DropDependent(b, c.putBack); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestDependentNotice(t *testing.T) {
	queued := bead("q", beadtype.StageImplement)
	queued.Title = "Queued"
	earlier := bead("a", "")
	earlier.Title = "Earlier"
	held := bead("h", beadtype.StageImplement)
	held.Title, held.Status, held.Assignee = "Started", "in_progress", "eric"
	skipped := DependentOutcome{bead("s", ""), DependentSkip}

	cases := []struct {
		name string
		in   []DependentOutcome
		want []string
	}{
		{name: "empty"},
		{name: "all skipped", in: []DependentOutcome{skipped}},
		{
			name: "put back now",
			in:   []DependentOutcome{{queued, DependentUnreadied}},
			want: []string{`Not ready any more, as it builds on this: q "Queued"`, "Re-plan or drop them."},
		},
		{
			name: "put back on an earlier attempt",
			in:   []DependentOutcome{{earlier, DependentUnreadied}},
			want: []string{`Not ready any more, as it builds on this: a "Earlier"`, "Re-plan or drop them."},
		},
		{
			name: "left without a holder after guard miss",
			in:   []DependentOutcome{{queued, DependentLeave}},
			want: []string{`Left as it is (implement open): q "Queued"`, "Re-plan or drop them."},
		},
		{
			name: "mixed with holder and skipped",
			in:   []DependentOutcome{{held, DependentLeave}, skipped, {earlier, DependentUnreadied}, {queued, DependentLeave}},
			want: []string{
				`Left as it is (implement in_progress, held by eric): h "Started"`,
				`Not ready any more, as it builds on this: a "Earlier"`,
				`Left as it is (implement open): q "Queued"`,
				"Re-plan or drop them.",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := DependentNotice(c.in); !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestDropPR(t *testing.T) {
	cases := []struct {
		name  string
		state string // "" for no PR
		want  Action
	}{
		{"no PR", "", Drop{Reason: LeadDrop}},
		{"open", "OPEN", Drop{Reason: LeadDrop}},
		{"closed", "CLOSED", Drop{Reason: LeadDrop}},
		{"merged first", "MERGED", PostMerge{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var p *ghtype.PR
			if c.state != "" {
				p = pr("a")
				p.State = c.state
			}
			if got := DropPR(p, LeadDrop); got != c.want {
				t.Errorf("got %#v, want %#v", got, c.want)
			}
		})
	}
}

func TestDropLabels(t *testing.T) {
	cases := []struct {
		name   string
		labels []string
		want   []string
	}{
		{name: "none"},
		{
			name:   "all lifecycle markers",
			labels: []string{beadtype.Ready, Refined, RefineSent, QueueRequest, beadtype.Replan, beadtype.SetAside, "area:ui", beadtype.NeedsHuman, beadtype.DropRequested},
			want:   []string{beadtype.Ready, Refined, RefineSent, QueueRequest, beadtype.Replan, beadtype.SetAside, beadtype.NeedsHuman, beadtype.DropRequested},
		},
		{
			name:   "stage and drop-requested",
			labels: []string{"area:cli", beadtype.StageImplement, beadtype.DropRequested, "size:s"},
			want:   []string{beadtype.StageImplement, beadtype.DropRequested},
		},
		{
			name:   "waiting on the lead",
			labels: []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.DropRequested, beadtype.TierAdvanced},
			want:   []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.DropRequested},
		},
		{
			name:   "multiple stage labels",
			labels: []string{beadtype.StageImplement, beadtype.StageCI},
			want:   []string{beadtype.StageImplement, beadtype.StageCI},
		},
		{
			name:   "non-pipeline labels kept",
			labels: []string{"area:ui", "size:m", beadtype.TierAdvanced, "custom"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DropLabels(&beadtype.Bead{Labels: c.labels})
			if !slices.Equal(got, c.want) {
				t.Errorf("DropLabels(%v) = %v, want %v", c.labels, got, c.want)
			}
		})
	}
	t.Run("closed lifecycle after stripping labels", func(t *testing.T) {
		b := beadtype.Bead{
			Status: beadtype.StatusDeferred,
			Labels: []string{Refined, QueueRequest, beadtype.SetAside, beadtype.DropRequested, "area:ui"},
		}
		remove := DropLabels(&b)
		b.Labels = slices.DeleteFunc(b.Labels, func(label string) bool { return slices.Contains(remove, label) })
		b.Status = beadtype.StatusClosed
		if got, err := Lifecycle(LifecycleInput{Bead: b}); err != nil || got != LifecycleClosed {
			t.Errorf("Lifecycle after drop with labels %v = %q, %v, want closed", b.Labels, got, err)
		}
	})
}

func TestDropClearsPlanEditOnlyAfterClose(t *testing.T) {
	b := beadtype.Bead{Status: beadtype.StatusOpen, Labels: []string{PlanEditPending, beadtype.DropRequested, "size:s"}}
	if got := DropLabelsBeforeClose(&b); len(got) != 0 {
		t.Fatalf("removed before closing: %v", got)
	}
	b.Status = beadtype.StatusClosed
	if got := DropLabels(&b); !slices.Equal(got, []string{PlanEditPending, beadtype.DropRequested}) {
		t.Fatalf("labels to remove on close: %v", got)
	}
}

func TestDropLabelsBeforeClose(t *testing.T) {
	cases := []struct {
		name   string
		labels []string
		want   []string
	}{
		{name: "none"},
		{
			name:   "stage and drop-requested",
			labels: []string{"area:cli", beadtype.StageImplement, beadtype.DropRequested, "size:s", Refined},
			want:   []string{beadtype.StageImplement, Refined},
		},
		{
			name:   "waiting on the lead",
			labels: []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.DropRequested, beadtype.TierAdvanced},
			want:   []string{beadtype.StageReview, beadtype.NeedsHuman},
		},
		{
			name:   "only drop-requested",
			labels: []string{"area:ui", beadtype.DropRequested},
		},
		{
			name:   "no request: stage kept until closed",
			labels: []string{"area:cli", beadtype.StageCI, Refined},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := DropLabelsBeforeClose(&beadtype.Bead{Labels: c.labels}); !slices.Equal(got, c.want) {
				t.Errorf("DropLabelsBeforeClose(%v) = %v, want %v", c.labels, got, c.want)
			}
		})
	}
}

func TestClosedAs(t *testing.T) {
	cases := []struct{ name, reason, want string }{
		{"merged", MergedReason("https://github.com/o/r/pull/7", "abc"), ClosedMerged},
		{"merged, no sha", MergedReason("https://github.com/o/r/pull/7", ""), ClosedMerged},
		{"dropped", DroppedReason(LeadDrop), ClosedDropped},
		{"dropped before close reasons", "Dropped by the lead", ClosedDropped},
		{"PR closed before close reasons", "PR https://github.com/o/r/pull/7 was closed without merging", ClosedDropped},
		{"epic", EpicReason, ""},
		{"already done", AlreadyDoneReason("cli/flags.go:12"), ""},
		{"by hand", "done", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ClosedAs(c.reason); got != c.want {
				t.Errorf("ClosedAs(%q) = %q, want %q", c.reason, got, c.want)
			}
		})
	}
	if got := AlreadyDoneReason("  cli/flags.go:12  "); got != "Already done: cli/flags.go:12" {
		t.Errorf("AlreadyDoneReason = %q", got)
	}
}

// Undropped leaves out exactly the beads with a drop request, keeps the rest
// in order, and leaves its input as it was.
func TestUndropped(t *testing.T) {
	for _, c := range []struct {
		name string
		in   []beadtype.Bead
		want []string
	}{
		{"none", nil, nil},
		{"no requests", []beadtype.Bead{*bead("a", beadtype.StageImplement), *bead("b", beadtype.StageMerge)}, []string{"a", "b"}},
		{"mixed", []beadtype.Bead{
			*bead("a", beadtype.StageImplement),
			*bead("d", beadtype.StageMerge, beadtype.DropRequested),
			*bead("b", "", beadtype.NeedsHuman),
			*bead("e", "", beadtype.DropRequested),
		}, []string{"a", "b"}},
		{"all requested", []beadtype.Bead{*bead("d", beadtype.StageReview, beadtype.DropRequested)}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := slices.Clone(c.in)
			var got []string
			for _, b := range Undropped(c.in) {
				got = append(got, b.ID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			if !slices.EqualFunc(c.in, before, func(a, b beadtype.Bead) bool { return a.ID == b.ID }) {
				t.Errorf("input changed to %v", c.in)
			}
		})
	}
}

func TestDropRequests(t *testing.T) {
	for _, c := range []struct {
		name string
		in   []beadtype.Bead
		want []string
	}{
		{"none", nil, nil},
		{"no requests", []beadtype.Bead{*bead("a", beadtype.StageImplement)}, nil},
		{"mixed", []beadtype.Bead{
			*bead("a", beadtype.StageImplement),
			*bead("d", beadtype.StageMerge, beadtype.DropRequested),
			*bead("b", "", beadtype.NeedsHuman),
			*bead("e", "", beadtype.DropRequested),
		}, []string{"d", "e"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, b := range DropRequests(c.in) {
				got = append(got, b.ID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
