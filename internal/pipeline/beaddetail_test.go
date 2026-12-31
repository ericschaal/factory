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
