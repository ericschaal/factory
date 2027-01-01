package pipeline

import (
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestDetailLastRound(t *testing.T) {
	b := beadtype.Bead{ID: "b-2", Type: "task", Status: "open"}
	asks := []contract.Question{{Ask: "?", Options: []contract.Option{{Choice: "Park", Then: contract.ThenPark}}}}
	for _, tt := range []struct {
		name string
		s    State
		want bool
	}{
		{"first round", State{Planning: asks}, false},
		{"rounds left", State{Planning: asks, PlanRounds: contract.MaxPlanRounds - 1}, false},
		{"the last round", State{Planning: asks, PlanRounds: contract.MaxPlanRounds}, true},
		{"no questions", State{PlanRounds: contract.MaxPlanRounds}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := Detail(&b, ColShaping, tt.s, false, time.Time{}, func(string) string { return "" })
			if d.LastRound != tt.want {
				t.Errorf("last round %v, want %v", d.LastRound, tt.want)
			}
			if len(d.Planning) == 1 && d.Planning[0].Options[0].Then != contract.ThenPark {
				t.Errorf("the option's effect is lost: %+v", d.Planning[0].Options[0])
			}
		})
	}
}

// The panel names the beads a bead refers to, and shows its question only
// while the bead waits for the lead.
func TestDetail(t *testing.T) {
	q := &contract.Question{ID: "2", Proposal: "I'll retry.", Ask: "Retry?", Pick: "A", Why: "It is safe.",
		Options: []contract.Option{{Choice: "Retry", Consequence: "it runs again"}, {Choice: "Fix docker, then answer", Consequence: "it waits", Lead: contract.LeadActs}}}
	titles := map[string]string{"e-1": "Epic"}
	title := func(id string) string { return titles[id] }
	waiting := beadtype.Bead{ID: "b-1", Status: "blocked", Parent: "e-1", Labels: []string{beadtype.NeedsHuman}}
	for _, tt := range []struct {
		name         string
		b            beadtype.Bead
		s            State
		wantQuestion bool
	}{
		{"waiting with a question", waiting, State{PR: "https://x/pull/1", Question: q}, true},
		{"waiting with no question recorded", waiting, State{PR: "https://x/pull/1"}, false},
		{"answered", func() beadtype.Bead { b := waiting; b.Labels = nil; b.Status = "open"; return b }(), State{PR: "https://x/pull/1", Question: q}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := Detail(&tt.b, ColBuilding, tt.s, false, time.Time{}, title)
			if d.Parent == nil || *d.Parent != (Ref{"e-1", "Epic"}) || d.PR != "https://x/pull/1" {
				t.Errorf("refs: %+v", d)
			}
			if (d.Question != nil) != tt.wantQuestion {
				t.Fatalf("question %+v, want one: %v", d.Question, tt.wantQuestion)
			}
			if d.Question != nil {
				if d.Question.ID != "2" || len(d.Question.Options) != 2 || d.Question.Options[1].Letter != "B" || !d.Question.Options[1].Waits || d.Question.Options[0].Waits {
					t.Errorf("question: %+v", d.Question)
				}
			}
		})
	}
}

func TestDetailFollowUpDescription(t *testing.T) {
	const originPR = "https://github.com/acme/project/pull/17"
	for _, tc := range []struct{ name, description, want string }{
		{"escaped", "Fix a regression.\n\nEscaped from " + originPR + ", merged as abcdef0.", originPR},
		{"review", "Follow-up from the review of " + originPR + " (b-origin)", originPR},
		{"number only", "Follow-up from the review of PR #17: Fix the layout.", "#17"},
		{"unrelated", "Compare with " + originPR, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := beadtype.Bead{
				ID: "b-found", Description: tc.description,
				Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "b-origin"}},
			}
			d := Detail(&b, ColShaping, State{PR: "https://github.com/acme/project/pull/19"}, false, time.Now(), func(string) string { return "" })
			if d.Source != "follow-up" || d.From == nil || d.From.ID != "b-origin" || d.FromPR != tc.want {
				t.Errorf("source = (%q, %+v, %q), want follow-up from b-origin with PR %q", d.Source, d.From, d.FromPR, tc.want)
			}
		})
	}
}

func TestDetailParent(t *testing.T) {
	openEpic := beadtype.Bead{ID: "e-1", Title: "Open epic", Status: beadtype.StatusOpen}
	emptyOpenEpic := beadtype.Bead{ID: "e-1", Title: "", Status: beadtype.StatusOpen}
	closedEpic := &beadtype.Bead{ID: "e-1", Title: "Closed epic", Status: beadtype.StatusClosed}
	customEpic := &beadtype.Bead{ID: "e-1", Title: "Custom epic", Status: "in_review"}

	for _, tc := range []struct {
		name         string
		parentID     string
		seen         *BoardBead
		open         []beadtype.Bead
		fetched      *beadtype.Bead
		wantTitle    string
		wantResolved bool
	}{
		{
			name:         "no parent",
			seen:         &BoardBead{Parent: "e-1", Epic: "Card epic"},
			open:         []beadtype.Bead{openEpic},
			fetched:      closedEpic,
			wantTitle:    "",
			wantResolved: true,
		},
		{
			name:         "matching card title beats open list and fallback",
			parentID:     "e-1",
			seen:         &BoardBead{Parent: "e-1", Epic: "Card epic"},
			open:         []beadtype.Bead{openEpic},
			fetched:      closedEpic,
			wantTitle:    "Card epic",
			wantResolved: true,
		},
		{
			name:         "mismatched card parent falls through to open list",
			parentID:     "e-1",
			seen:         &BoardBead{Parent: "e-other", Epic: "Other epic"},
			open:         []beadtype.Bead{openEpic},
			fetched:      closedEpic,
			wantTitle:    "Open epic",
			wantResolved: true,
		},
		{
			name:         "mismatched card parent without open match needs lookup",
			parentID:     "e-1",
			seen:         &BoardBead{Parent: "e-other", Epic: "Other epic"},
			wantTitle:    "",
			wantResolved: false,
		},
		{
			name:         "matching card with empty title falls through to open list",
			parentID:     "e-1",
			seen:         &BoardBead{Parent: "e-1", Epic: ""},
			open:         []beadtype.Bead{openEpic},
			wantTitle:    "Open epic",
			wantResolved: true,
		},
		{
			name:         "matching card with empty title and no open match needs lookup",
			parentID:     "e-1",
			seen:         &BoardBead{Parent: "e-1", Epic: ""},
			wantTitle:    "",
			wantResolved: false,
		},
		{
			name:         "open-list match with empty title is resolved without lookup",
			parentID:     "e-1",
			open:         []beadtype.Bead{emptyOpenEpic},
			wantTitle:    "",
			wantResolved: true,
		},
		{
			name:         "open-list match with empty title beats fallback",
			parentID:     "e-1",
			open:         []beadtype.Bead{emptyOpenEpic},
			fetched:      closedEpic,
			wantTitle:    "",
			wantResolved: true,
		},
		{
			name:         "unmatched parent without fallback needs lookup",
			parentID:     "e-1",
			open:         []beadtype.Bead{{ID: "e-other", Title: "Other", Status: beadtype.StatusOpen}},
			wantTitle:    "",
			wantResolved: false,
		},
		{
			name:         "fallback parent in built-in open status",
			parentID:     "e-1",
			fetched:      &beadtype.Bead{ID: "e-1", Title: "Open", Status: beadtype.StatusOpen},
			wantTitle:    "Open",
			wantResolved: true,
		},
		{
			name:         "fallback parent in built-in in_progress status",
			parentID:     "e-1",
			fetched:      &beadtype.Bead{ID: "e-1", Title: "Active", Status: beadtype.StatusInProgress},
			wantTitle:    "Active",
			wantResolved: true,
		},
		{
			name:         "fallback parent in built-in blocked status",
			parentID:     "e-1",
			fetched:      &beadtype.Bead{ID: "e-1", Title: "Blocked", Status: beadtype.StatusBlocked},
			wantTitle:    "Blocked",
			wantResolved: true,
		},
		{
			name:         "fallback parent in built-in deferred status",
			parentID:     "e-1",
			fetched:      &beadtype.Bead{ID: "e-1", Title: "Deferred", Status: beadtype.StatusDeferred},
			wantTitle:    "Deferred",
			wantResolved: true,
		},
		{
			name:         "fallback parent in built-in closed status",
			parentID:     "e-1",
			fetched:      closedEpic,
			wantTitle:    "Closed epic",
			wantResolved: true,
		},
		{
			name:         "fallback parent with custom status is excluded",
			parentID:     "e-1",
			fetched:      customEpic,
			wantTitle:    "",
			wantResolved: true,
		},
		{
			name:         "fallback parent with empty status is excluded",
			parentID:     "e-1",
			fetched:      &beadtype.Bead{ID: "e-1", Title: "Unknown", Status: ""},
			wantTitle:    "",
			wantResolved: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotTitle, gotResolved := DetailParent(tc.parentID, tc.seen, tc.open, tc.fetched)
			if gotTitle != tc.wantTitle || gotResolved != tc.wantResolved {
				t.Errorf("DetailParent = (%q, %v), want (%q, %v)", gotTitle, gotResolved, tc.wantTitle, tc.wantResolved)
			}
		})
	}
}

func TestDetailChildren(t *testing.T) {
	for _, tc := range []struct {
		name string
		kids []beadtype.Bead
		want []Ref
	}{
		{
			name: "empty",
		},
		{
			name: "built-in statuses retain input order",
			kids: []beadtype.Bead{
				{ID: "b-5", Title: "Closed", Status: beadtype.StatusClosed},
				{ID: "b-2", Title: "Open", Status: beadtype.StatusOpen},
				{ID: "b-4", Title: "Deferred", Status: beadtype.StatusDeferred},
				{ID: "b-1", Title: "Blocked", Status: beadtype.StatusBlocked},
				{ID: "b-3", Title: "In progress", Status: beadtype.StatusInProgress},
			},
			want: []Ref{
				{ID: "b-5", Title: "Closed"},
				{ID: "b-2", Title: "Open"},
				{ID: "b-4", Title: "Deferred"},
				{ID: "b-1", Title: "Blocked"},
				{ID: "b-3", Title: "In progress"},
			},
		},
		{
			name: "custom statuses excluded while keeping built-in order",
			kids: []beadtype.Bead{
				{ID: "b-c1", Title: "Custom first", Status: "in_review"},
				{ID: "b-2", Title: "Second", Status: beadtype.StatusOpen},
				{ID: "b-c2", Title: "Empty status", Status: ""},
				{ID: "b-1", Title: "First", Status: beadtype.StatusClosed},
				{ID: "b-c3", Title: "Custom last", Status: "tombstone"},
			},
			want: []Ref{
				{ID: "b-2", Title: "Second"},
				{ID: "b-1", Title: "First"},
			},
		},
		{
			name: "all custom statuses",
			kids: []beadtype.Bead{
				{ID: "b-c1", Title: "Review", Status: "in_review"},
				{ID: "b-c2", Title: "Archived", Status: "archived"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetailChildren(tc.kids); !slices.Equal(got, tc.want) {
				t.Errorf("DetailChildren = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDetailColumn(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * DoneFor)
	for _, tc := range []struct {
		name       string
		b          beadtype.Bead
		s          State
		dropFailed bool
		wantBoard  string
		wantDetail string
	}{
		{
			name:       "open bead keeps board column",
			b:          beadtype.Bead{ID: "b-1", Type: "task", Status: beadtype.StatusOpen},
			wantBoard:  ColShaping,
			wantDetail: ColShaping,
		},
		{
			name:       "building bead keeps board column",
			b:          beadtype.Bead{ID: "b-2", Type: "task", Status: beadtype.StatusInProgress, Labels: []string{beadtype.StageCI}},
			wantBoard:  ColBuilding,
			wantDetail: ColBuilding,
		},
		{
			name:       "recent closed bead is Done",
			b:          beadtype.Bead{ID: "b-3", Type: "task", Status: beadtype.StatusClosed, UpdatedAt: now.Add(-time.Hour)},
			wantBoard:  ColDone,
			wantDetail: ColDone,
		},
		{
			name:       "old closed bead falls back to Done",
			b:          beadtype.Bead{ID: "b-4", Type: "task", Status: beadtype.StatusClosed, UpdatedAt: old},
			wantBoard:  "",
			wantDetail: ColDone,
		},
		{
			name:       "epic falls back to Done",
			b:          beadtype.Bead{ID: "e-1", Type: "epic", Status: beadtype.StatusOpen},
			wantBoard:  "",
			wantDetail: ColDone,
		},
		{
			name:       "illegal old closed bead stays Needs you",
			b:          beadtype.Bead{ID: "b-6", Type: "task", Status: beadtype.StatusClosed, UpdatedAt: old, Labels: []string{beadtype.SetAside}},
			wantBoard:  ColNeedsYou,
			wantDetail: ColNeedsYou,
		},
		{
			name:       "drop failed bead stays Needs you",
			b:          beadtype.Bead{ID: "b-7", Type: "task", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageCI, beadtype.DropRequested}},
			dropFailed: true,
			wantBoard:  ColNeedsYou,
			wantDetail: ColNeedsYou,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if gotBoard := Column(&tc.b, tc.s, tc.dropFailed, now); gotBoard != tc.wantBoard {
				t.Errorf("Column = %q, want %q", gotBoard, tc.wantBoard)
			}
			if gotDetail := DetailColumn(&tc.b, tc.s, tc.dropFailed, now); gotDetail != tc.wantDetail {
				t.Errorf("DetailColumn = %q, want %q", gotDetail, tc.wantDetail)
			}
		})
	}
}

func TestHistory(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	comments := []Entry{{Time: at, Who: "lead", What: "comment", Detail: "Go with B:\nNever rerun."}}
	events := []Entry{
		{Time: at.Add(-time.Second), What: "answered", Detail: "Go with B: Never rerun."},
		{Time: at.Add(-time.Hour), What: "answered", Detail: "Go with B: Never rerun."},
		{Time: at.Add(time.Minute), What: "merged", Link: "https://x/pull/1"},
	}
	for _, tc := range []struct {
		name     string
		comments []Entry
		want     []string
	}{
		{"events only", nil, []string{"merged@09:01", "You answered@08:59", "You answered@08:00"}},
		{"merged without repeated event", comments, []string{"merged@09:01", "comment@09:00", "You answered@08:00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, e := range History(events, tc.comments) {
				got = append(got, e.What+"@"+e.Time.Format("15:04"))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("history %v, want %v", got, tc.want)
			}
		})
	}
}
