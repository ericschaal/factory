package pipeline

import (
	"maps"
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestWithStatus(t *testing.T) {
	bs := []beadtype.Bead{
		{ID: "a", Status: "open"},
		{ID: "b", Status: "in_progress"},
		{ID: "c", Status: "open"},
		{ID: "d", Status: "blocked"},
	}
	for _, c := range []struct {
		status string
		want   []string
	}{
		{"open", []string{"a", "c"}},
		{"in_progress", []string{"b"}},
		{"deferred", nil},
	} {
		t.Run(c.status, func(t *testing.T) {
			var got []string
			for _, b := range WithStatus(bs, c.status) {
				got = append(got, b.ID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			if len(bs) != 4 || bs[1].ID != "b" {
				t.Errorf("input changed to %v", bs)
			}
		})
	}
}

func TestNeedOf(t *testing.T) {
	const (
		drop  = beadtype.DropRequested
		human = beadtype.NeedsHuman
		merge = beadtype.StageMerge
	)
	for _, c := range []struct {
		name       string
		status     string
		labels     []string
		dropFailed bool
		autoMerge  bool
		want       Need
	}{
		{name: "failed drop", status: "open", labels: []string{drop}, dropFailed: true, want: NeedDropFailed},
		{name: "failed drop before a question and a merge", status: "open", labels: []string{merge, human, drop}, dropFailed: true, want: NeedDropFailed},
		{name: "failed drop of a deferred bead", status: "deferred", labels: []string{drop}, dropFailed: true, want: NeedDropFailed},
		{name: "failed drop no longer requested", status: "open", labels: []string{beadtype.StageCI}, dropFailed: true, want: NeedNothing},
		{name: "question after a failed drop no longer requested", status: "blocked", labels: []string{human}, dropFailed: true, want: NeedAnswer},

		{name: "pending drop", status: "open", labels: []string{drop}, want: NeedNothing},
		{name: "pending drop hides a question", status: "blocked", labels: []string{beadtype.StageReview, human, drop}, want: NeedNothing},
		{name: "pending drop hides a merge", status: "open", labels: []string{merge, drop}, want: NeedNothing},

		{name: "question", status: "blocked", labels: []string{beadtype.StageImplement, human}, want: NeedAnswer},
		{name: "question with auto-merge", status: "blocked", labels: []string{merge, human}, autoMerge: true, want: NeedAnswer},
		{name: "question before a merge", status: "open", labels: []string{merge, human}, want: NeedAnswer},

		{name: "merge by hand", status: "open", labels: []string{merge}, want: NeedMergeLook},
		{name: "merge with auto-merge", status: "open", labels: []string{merge}, autoMerge: true, want: NeedNothing},
		{name: "merge in progress", status: "in_progress", labels: []string{merge}, want: NeedNothing},
		{name: "merge blocked", status: "blocked", labels: []string{merge}, want: NeedNothing},
		{name: "implement", status: "open", labels: []string{beadtype.StageImplement}, want: NeedNothing},
		{name: "changes", status: "open", labels: []string{beadtype.StageChanges}, want: NeedNothing},
		{name: "ci", status: "open", labels: []string{beadtype.StageCI}, want: NeedNothing},
		{name: "review", status: "open", labels: []string{beadtype.StageReview}, want: NeedNothing},
		{name: "no stage", status: "open", want: NeedNothing},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := beadtype.Bead{Status: c.status, Labels: c.labels}
			if got := NeedOf(&b, c.dropFailed, c.autoMerge); got != c.want {
				t.Errorf("NeedOf(%s %v, dropFailed %v, autoMerge %v) = %d, want %d",
					c.status, c.labels, c.dropFailed, c.autoMerge, got, c.want)
			}
		})
	}
}

func TestStatusWord(t *testing.T) {
	for _, c := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"agent", beadtype.Bead{Status: "in_progress", Assignee: runrec.RunPrefix + "123", Labels: []string{beadtype.StageImplement}}, "working"},
		{"hand claim", beadtype.Bead{Status: "in_progress", Assignee: "eric", Labels: []string{beadtype.StageImplement}}, "held:eric"},
		{"taken over", beadtype.Bead{Status: "blocked", Labels: []string{beadtype.StageReview}}, "held"},
		{"unstarted", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, "queued"},
		{"review slot", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageReview}}, "queued"},
		{"changes slot", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageChanges}}, "queued"},
		{"ci", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI}}, "waiting"},
		{"merge line", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageMerge}}, "waiting"},
		{"drop requested", beadtype.Bead{Status: "in_progress", Assignee: runrec.RunPrefix + "123", Labels: []string{beadtype.StageImplement, beadtype.DropRequested}}, "dropping"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := statusWord(&c.b); got != c.want {
				t.Errorf("statusWord = %q, want %q", got, c.want)
			}
		})
	}
}

func TestStatus(t *testing.T) {
	pr1 := "https://github.com/o/r/pull/1"
	pr2 := "https://github.com/o/r/pull/2"
	cases := []struct {
		name    string
		all     []beadtype.Bead
		prs     map[string]string
		ready   map[string]bool
		holders map[string]string
		want    RepoStatus
	}{
		{
			name: "working",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Build", Status: "in_progress", Assignee: runrec.RunPrefix + "42", Labels: []string{beadtype.StageImplement}},
			},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "Build", Stage: beadtype.StageImplement, Word: "working"}},
			},
		},
		{
			name: "held by person",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Manual", Status: "in_progress", Assignee: "eric", Labels: []string{beadtype.StageImplement}},
			},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "Manual", Stage: beadtype.StageImplement, Word: "held:eric"}},
			},
		},
		{
			name: "held blocked",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Paused", Status: "blocked", Labels: []string{beadtype.StageReview}},
			},
			prs: map[string]string{"b-1": pr1},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "Paused", Stage: beadtype.StageReview, Word: "held", PR: pr1}},
			},
		},
		{
			name: "dropping",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Cancel", Status: "in_progress", Assignee: runrec.RunPrefix + "7", Labels: []string{beadtype.StageImplement, beadtype.DropRequested}},
				{ID: "b-2", Title: "Drop deferred", Status: "deferred", Labels: []string{beadtype.DropRequested}},
				{ID: "b-3", Title: "Drop backlog", Status: "open", Labels: []string{beadtype.DropRequested}},
			},
			want: RepoStatus{
				Listed: []StatusRow{
					{ID: "b-1", Title: "Cancel", Stage: beadtype.StageImplement, Word: "dropping"},
					{ID: "b-2", Title: "Drop deferred", Stage: "", Word: "dropping"},
					{ID: "b-3", Title: "Drop backlog", Stage: "", Word: "dropping"},
				},
			},
		},
		{
			name: "queued with PR is listed",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "In review", Status: "open", Labels: []string{beadtype.StageReview}},
			},
			prs:   map[string]string{"b-1": pr1},
			ready: map[string]bool{},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-1", Title: "In review", Stage: beadtype.StageReview, Word: "queued", PR: pr1}},
			},
		},
		{
			name: "waiting on CI and merge",
			all: []beadtype.Bead{
				{ID: "b-ci", Title: "Tests", Status: "open", Labels: []string{beadtype.StageCI}},
				{ID: "b-merge", Title: "Land", Status: "open", Labels: []string{beadtype.StageMerge}},
			},
			prs: map[string]string{"b-ci": pr1, "b-merge": pr2},
			want: RepoStatus{
				Listed: []StatusRow{
					{ID: "b-merge", Title: "Land", Stage: beadtype.StageMerge, Word: "waiting", PR: pr2},
					{ID: "b-ci", Title: "Tests", Stage: beadtype.StageCI, Word: "waiting", PR: pr1},
				},
			},
		},
		{
			name: "slot count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "First", Status: "open", Labels: []string{beadtype.StageImplement}},
				{ID: "b-2", Title: "Second", Status: "open", Labels: []string{beadtype.StageChanges}},
			},
			ready: map[string]bool{"b-1": true, "b-2": true},
			want:  RepoStatus{Slot: 2},
		},
		{
			name: "dependency count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Blocked dep", Status: "open", Labels: []string{beadtype.StageImplement, "area:api"}},
				{ID: "b-2", Title: "Ready", Status: "open", Labels: []string{beadtype.StageImplement}},
			},
			ready:   map[string]bool{"b-2": true},
			holders: map[string]string{"area:api": "b-0"},
			want:    RepoStatus{Dep: 1, Slot: 1},
		},
		{
			name: "ready unknown counts as slot unless area held",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "No area", Status: "open", Labels: []string{beadtype.StageImplement}},
				{ID: "b-2", Title: "Held area", Status: "open", Labels: []string{beadtype.StageImplement, "area:ui"}},
			},
			ready:   nil,
			holders: map[string]string{"area:ui": "b-0"},
			want:    RepoStatus{Slot: 1, Work: map[string]int{"area:ui": 1}},
		},
		{
			name: "per area count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "API 1", Status: "open", Labels: []string{beadtype.StageImplement, "area:api"}},
				{ID: "b-2", Title: "API 2", Status: "open", Labels: []string{beadtype.StageImplement, "area:api"}},
				{ID: "b-3", Title: "CLI 1", Status: "open", Labels: []string{beadtype.StageImplement, "area:cli"}},
			},
			ready:   map[string]bool{"b-1": true, "b-2": true, "b-3": true},
			holders: map[string]string{"area:api": "h-api", "area:cli": "h-cli"},
			want:    RepoStatus{Work: map[string]int{"area:api": 2, "area:cli": 1}},
		},
		{
			name: "to approve count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Shaped, a risk", Status: "open", Labels: []string{beadtype.Ready, Refined, beadtype.RiskLabel("security")}},
				{ID: "b-2", Title: "Shaped, no risk", Status: "open", Labels: []string{beadtype.Ready, Refined}},
				{ID: "b-3", Title: "Not shaped, a risk", Status: "open", Labels: []string{beadtype.Ready, beadtype.RiskLabel("security")}},
				{ID: "b-4", Title: "Ready in stage", Status: "open", Labels: []string{beadtype.Ready, beadtype.StageImplement}},
				{ID: "b-5", Title: "Shaped, a risk, closed", Status: "closed", Labels: []string{beadtype.Ready, Refined, beadtype.RiskLabel("security")}},
			},
			ready: map[string]bool{"b-4": true},
			want:  RepoStatus{ToApprove: 1, Slot: 1},
		},
		{
			name: "unplanned count",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Needs plan", Status: "open"},
				{ID: "b-2", Title: "Epic", Type: "epic", Status: "open"},
				{ID: "b-3", Title: "Blocked", Status: "blocked"},
				{ID: "b-4", Title: "Needs human", Status: "blocked", Labels: []string{beadtype.NeedsHuman}},
			},
			want: RepoStatus{Unplanned: 1},
		},
		{
			name: "needs human excluded unless dropping",
			all: []beadtype.Bead{
				{ID: "b-1", Title: "Question", Status: "blocked", Labels: []string{beadtype.StageImplement, beadtype.NeedsHuman}},
				{ID: "b-2", Title: "Question dropped", Status: "blocked", Labels: []string{beadtype.StageImplement, beadtype.NeedsHuman, beadtype.DropRequested}},
			},
			want: RepoStatus{
				Listed: []StatusRow{{ID: "b-2", Title: "Question dropped", Stage: beadtype.StageImplement, Word: "dropping"}},
			},
		},
		{
			name: "stage rank order and id tiebreak",
			all: []beadtype.Bead{
				{ID: "z-impl", Title: "Impl Z", Status: "in_progress", Assignee: runrec.RunPrefix + "1", Labels: []string{beadtype.StageImplement}},
				{ID: "a-impl", Title: "Impl A", Status: "in_progress", Assignee: runrec.RunPrefix + "2", Labels: []string{beadtype.StageImplement}},
				{ID: "b-ci", Title: "CI", Status: "open", Labels: []string{beadtype.StageCI}},
				{ID: "b-rev", Title: "Review", Status: "in_progress", Assignee: runrec.RunPrefix + "3", Labels: []string{beadtype.StageReview}},
				{ID: "b-chg", Title: "Changes", Status: "in_progress", Assignee: runrec.RunPrefix + "4", Labels: []string{beadtype.StageChanges}},
				{ID: "b-mrg", Title: "Merge", Status: "open", Labels: []string{beadtype.StageMerge}},
			},
			want: RepoStatus{
				Listed: []StatusRow{
					{ID: "b-mrg", Title: "Merge", Stage: beadtype.StageMerge, Word: "waiting"},
					{ID: "b-chg", Title: "Changes", Stage: beadtype.StageChanges, Word: "working"},
					{ID: "b-rev", Title: "Review", Stage: beadtype.StageReview, Word: "working"},
					{ID: "b-ci", Title: "CI", Stage: beadtype.StageCI, Word: "waiting"},
					{ID: "a-impl", Title: "Impl A", Stage: beadtype.StageImplement, Word: "working"},
					{ID: "z-impl", Title: "Impl Z", Stage: beadtype.StageImplement, Word: "working"},
				},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			orig := slices.Clone(c.all)
			got := Status(c.all, c.prs, c.ready, c.holders, false)
			if !slices.Equal(got.Listed, c.want.Listed) {
				t.Errorf("Listed = %+v, want %+v", got.Listed, c.want.Listed)
			}
			if got.Slot != c.want.Slot || got.Dep != c.want.Dep || got.ToApprove != c.want.ToApprove || got.Unplanned != c.want.Unplanned {
				t.Errorf("counts = (slot:%d dep:%d toApprove:%d unplanned:%d), want (slot:%d dep:%d toApprove:%d unplanned:%d)",
					got.Slot, got.Dep, got.ToApprove, got.Unplanned,
					c.want.Slot, c.want.Dep, c.want.ToApprove, c.want.Unplanned)
			}
			if !maps.Equal(got.Work, c.want.Work) {
				t.Errorf("Work = %v, want %v", got.Work, c.want.Work)
			}
			for i := range orig {
				if c.all[i].ID != orig[i].ID {
					t.Errorf("input slice reordered at %d: got %q, want %q", i, c.all[i].ID, orig[i].ID)
				}
			}
		})
	}
}
