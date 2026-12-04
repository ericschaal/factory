package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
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
		{"a dead run holds it", "in_progress", "factory-run-1", false, DropWaitRun},
		{"held by hand", "in_progress", "eric", false, DropWaitRun},
		{"closed", "closed", "", false, DropClosed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := bead("b", beads.StageMerge, beads.DropRequested)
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
		want                          DependentStep
	}{
		{"queued", "open", "", beads.StageImplement, DependentUnready},
		{"claimed", "in_progress", "factory-run-1", beads.StageImplement, DependentLeave},
		{"held by hand", "in_progress", "eric", beads.StageImplement, DependentLeave},
		{"waiting on the lead", "blocked", "", beads.StageImplement, DependentLeave},
		{"deferred at implement", "deferred", "", beads.StageImplement, DependentLeave},
		{"in review", "open", "", beads.StageReview, DependentLeave},
		{"no stage", "open", "", "", DependentSkip},
		{"no stage, held by hand", "in_progress", "eric", "", DependentLeave},
		{"closed", "closed", "", beads.StageImplement, DependentSkip},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := bead("b", c.stage)
			b.Status, b.Assignee = c.status, c.assignee
			if got := DropDependent(b); got != c.want {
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
			var p *github.PR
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

func TestClosedAs(t *testing.T) {
	cases := []struct{ name, reason, want string }{
		{"merged", MergedReason("https://github.com/o/r/pull/7", "abc"), ClosedMerged},
		{"merged, no sha", MergedReason("https://github.com/o/r/pull/7", ""), ClosedMerged},
		{"dropped", DroppedReason(LeadDrop), ClosedDropped},
		{"dropped before close reasons", "Dropped by the lead", ClosedDropped},
		{"PR closed before close reasons", "PR https://github.com/o/r/pull/7 was closed without merging", ClosedDropped},
		{"epic", "Every child merged; last was x", ""},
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
			pr          *github.PR
			ci          string
		}{
			{"implement", beads.StageImplement, nil, ""},
			{"changes", beads.StageChanges, pr("a"), "fail"},
			{"review", beads.StageReview, pr("a"), "pass"},
			{"ci green", beads.StageCI, pr("a"), "pass"},
			{"merged by hand", beads.StageCI, &github.PR{State: "MERGED"}, ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				v := View{Bead: bead("b", c.stage, beads.DropRequested), State: st(), PR: c.pr, CI: github.CI{State: c.ci}}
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
				head.Bead.Labels = append(head.Bead.Labels, beads.DropRequested)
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
		drop := Candidate{Bead: bead("d", beads.StageReview, beads.DropRequested), Start: Start{Mode: "review"}}
		keep := Candidate{Bead: bead("k", beads.StageImplement), Start: Start{Mode: "new"}}
		got := Schedule([]Candidate{drop, keep}, nil, Slots{Global: 2, Repo: 2})
		if len(got) != 1 || got[0].Bead.ID != "k" {
			t.Errorf("got %v, want only k", got)
		}
	})
}
