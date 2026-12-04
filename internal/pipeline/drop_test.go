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
			labels: []string{"area:ui", "size:m", beadtype.TierAdvanced, Refined},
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
}

func TestDropLabelsSplit(t *testing.T) {
	cases := []struct {
		name          string
		labels        []string
		before, after []string
	}{
		{name: "none"},
		{
			name:   "stage and drop-requested",
			labels: []string{"area:cli", beadtype.StageImplement, beadtype.DropRequested, "size:s"},
			before: []string{beadtype.StageImplement},
			after:  []string{beadtype.DropRequested},
		},
		{
			name:   "waiting on the lead",
			labels: []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.DropRequested, beadtype.TierAdvanced},
			before: []string{beadtype.StageReview, beadtype.NeedsHuman},
			after:  []string{beadtype.DropRequested},
		},
		{
			name:   "only drop-requested left",
			labels: []string{"area:ui", beadtype.DropRequested},
			after:  []string{beadtype.DropRequested},
		},
		{
			name:   "no request: stage kept until closed",
			labels: []string{"area:cli", beadtype.StageCI},
			after:  []string{beadtype.StageCI},
		},
		{
			name:   "no request, waiting on the lead",
			labels: []string{beadtype.StageReview, beadtype.NeedsHuman, "size:m"},
			after:  []string{beadtype.StageReview, beadtype.NeedsHuman},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before, after := DropLabelsSplit(&beadtype.Bead{Labels: c.labels})
			if !slices.Equal(before, c.before) || !slices.Equal(after, c.after) {
				t.Errorf("DropLabelsSplit(%v) = %v, %v; want %v, %v", c.labels, before, after, c.before, c.after)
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
		{"by hand", "done", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ClosedAs(c.reason); got != c.want {
				t.Errorf("ClosedAs(%q) = %q, want %q", c.reason, got, c.want)
			}
		})
	}
}

// A drop-requested bead is left to the tick's drop step: Decide, MergeLine
// and Schedule never act on it, whatever else holds.
func TestDropRequestedIsSkipped(t *testing.T) {
	t.Run("Decide", func(t *testing.T) {
		for _, c := range []struct {
			name, stage string
			pr          *ghtype.PR
			ci          string
		}{
			{"implement", beadtype.StageImplement, nil, ""},
			{"changes", beadtype.StageChanges, pr("a"), "fail"},
			{"review", beadtype.StageReview, pr("a"), "pass"},
			{"ci green", beadtype.StageCI, pr("a"), "pass"},
			{"merged by hand", beadtype.StageCI, &ghtype.PR{State: "MERGED"}, ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				v := View{Bead: bead("b", c.stage, beadtype.DropRequested), State: st(), PR: c.pr, CI: ghtype.CI{State: c.ci}}
				if got := Decide(v, policy()); got != dropWait {
					t.Errorf("got %#v, want %#v", got, dropWait)
				}
			})
		}
	})
	t.Run("MergeLine", func(t *testing.T) {
		p := policy()
		p.AutoMerge = true
		for _, c := range []struct {
			name  string
			queue bool
		}{{"merge", false}, {"merge queue", true}} {
			t.Run(c.name, func(t *testing.T) {
				p.MergeQueue = c.queue
				head := line("a", "a1", "a1", t0, true)
				head.Bead.Labels = append(head.Bead.Labels, beadtype.DropRequested)
				next := line("b", "b1", "b1", t0.Add(1), true)
				got := MergeLine([]View{head, next}, nil, p, t0)
				if got["a"] != dropWait {
					t.Errorf("drop-requested head: got %#v", got["a"])
				}
				// It holds no place: the next bead is the head of the line.
				want := "Merge"
				if c.queue {
					want = "Enqueue"
				}
				if describe(got["b"]) != want {
					t.Errorf("next bead: got %#v, want %s", got["b"], want)
				}
			})
		}
	})
	t.Run("Schedule", func(t *testing.T) {
		drop := Candidate{Bead: bead("d", beadtype.StageReview, beadtype.DropRequested), Start: Start{Mode: "review"}}
		keep := Candidate{Bead: bead("k", beadtype.StageImplement), Start: Start{Mode: "new"}}
		got := Schedule([]Candidate{drop, keep}, nil, Slots{Global: 2, Repo: 2})
		if len(got) != 1 || got[0].Bead.ID != "k" {
			t.Errorf("got %v, want only k", got)
		}
	})
}
