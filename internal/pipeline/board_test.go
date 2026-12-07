package pipeline

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

func TestColumn(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"filed", beadtype.Bead{Status: "open"}, ColBacklog},
		{"deferred", beadtype.Bead{Status: "deferred"}, ColBacklog},
		{"ready", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready}}, ColBacklog},
		{"selected, not taken", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, ColSelected},
		{"a run holds it", beadtype.Bead{Status: "in_progress", Assignee: "run-1", Labels: []string{beadtype.StageImplement}}, ColBuilding},
		{"sent back for changes", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageChanges}}, ColBuilding},
		{"ci", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI}}, ColBuilding},
		{"review", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageReview}}, ColBuilding},
		{"merge, waiting on the lead", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageMerge, beadtype.NeedsHuman}}, ColBuilding},
		{"closed today", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-time.Hour)}, ColDone},
		{"closed long ago", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-DoneFor - time.Hour)}, ""},
		{"epic", beadtype.Bead{Status: "open", Type: "epic"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Column(&tt.b, now); got != tt.want {
				t.Errorf("Column = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBoard(t *testing.T) {
	ready := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s", beadtype.AllowWorkflows}}
	v := Board(&ready, ColBacklog)
	if !v.Selectable || v.Seen != Hash(&ready) || v.Size != "s" || len(v.Risks) != 1 || v.NotWhy != "" {
		t.Errorf("ready bead: %+v", v)
	}
	edited := ready
	edited.Design = "x.go"
	if v := Board(&edited, ColBacklog); v.Selectable || v.Seen != "" || !strings.Contains(v.NotWhy, "out of scope") {
		t.Errorf("a ready bead edited below the bar: %+v", v)
	}
	filed := beadtype.Bead{ID: "b-2", Status: "open"}
	if v := Board(&filed, ColBacklog); v.Selectable || v.NotWhy != "" {
		t.Errorf("a bead filed for more planning: %+v", v)
	}
	staged := ready
	staged.Labels = append(slices.Clone(ready.Labels), beadtype.StageImplement)
	if v := Board(&staged, ColSelected); v.Selectable {
		t.Errorf("a selected bead is selectable: %+v", v)
	}
}

// The panel names the beads a bead refers to, and shows its question only
// while the bead waits for the lead.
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
			d := Detail(&b, ColBacklog, tt.s, func(string) string { return "" })
			if d.LastRound != tt.want {
				t.Errorf("last round %v, want %v", d.LastRound, tt.want)
			}
			if len(d.Planning) == 1 && d.Planning[0].Options[0].Then != contract.ThenPark {
				t.Errorf("the option's effect is lost: %+v", d.Planning[0].Options[0])
			}
		})
	}
}

func TestDetail(t *testing.T) {
	q := &contract.Question{ID: "2", Proposal: "I'll retry.", Ask: "Retry?", Pick: "A", Why: "It is safe.",
		Options: []contract.Option{{Choice: "Retry", Consequence: "it runs again"}, {Choice: "Fix docker, then answer", Consequence: "it waits", Lead: contract.LeadActs}}}
	titles := map[string]string{"e-1": "Epic", "d-1": "Dep"}
	title := func(id string) string { return titles[id] }
	waiting := beadtype.Bead{ID: "b-1", Status: "blocked", Parent: "e-1", Labels: []string{beadtype.NeedsHuman},
		Dependencies: []beadtype.Dep{{DependsOn: "e-1", Type: "parent-child"}, {DependsOn: "d-1", Type: "blocks"}}}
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
			d := Detail(&tt.b, ColBuilding, tt.s, title)
			if d.Parent == nil || *d.Parent != (Ref{"e-1", "Epic"}) || len(d.Deps) != 1 || d.Deps[0] != (Ref{"d-1", "Dep"}) || d.PR != "https://x/pull/1" {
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

func TestHistory(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	comments := []Entry{{Time: at, Who: "lead", What: "comment", Detail: "Go with B:\nNever rerun."}}
	events := []Entry{
		{Time: at.Add(-time.Second), What: "answered", Detail: "Go with B: Never rerun."},
		{Time: at.Add(-time.Hour), What: "answered", Detail: "Go with B: Never rerun."},
		{Time: at.Add(time.Minute), What: "merged", Link: "https://x/pull/1"},
	}
	var got []string
	for _, e := range History(events, comments) {
		got = append(got, e.What+"@"+e.Time.Format("15:04"))
	}
	if want := []string{"merged@09:01", "comment@09:00", "You answered@08:00"}; !slices.Equal(got, want) {
		t.Errorf("history %v, want %v", got, want)
	}
}

func TestPlannerSince(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	asked := Entry{Time: at, What: events.ReplanAsked}
	started := Entry{Time: at.Add(time.Minute), What: events.ReplanStarted}
	ended := Entry{Time: at.Add(2 * time.Minute), What: events.ReplanEnded}
	for _, tt := range []struct {
		name string
		evs  []Entry
		want time.Time
	}{
		{"queued", []Entry{asked}, time.Time{}},
		{"working", []Entry{asked, started}, started.Time},
		{"ended", []Entry{asked, started, ended}, time.Time{}},
		{"sent again after a failure", []Entry{asked, started, ended, {Time: at.Add(time.Hour), What: events.ReplanAsked}}, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := PlannerSince(tt.evs); !got.Equal(tt.want) {
				t.Errorf("PlannerSince = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReplannable(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"filed for planning", beadtype.Bead{Status: "open"}, ""},
		{"ready", beadtype.Bead{Status: "open", Labels: []string{beadtype.Ready}}, ""},
		{"deferred", beadtype.Bead{Status: "deferred"}, ""},
		{"epic", beadtype.Bead{Status: "open", Type: "epic"}, "an epic"},
		{"selected", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, "you selected it"},
		{"held", beadtype.Bead{Status: "open", Assignee: "eric"}, "eric holds it"},
		{"closed", beadtype.Bead{Status: "closed"}, "closed"},
		{"replanning", beadtype.Bead{Status: "open", Labels: []string{beadtype.Replan}}, "replanning it already"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := Replannable(&tt.b)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestReplanAnswer(t *testing.T) {
	qs := []contract.Question{
		{Ask: "CSV or JSON?", Pick: "A", Options: []contract.Option{{Choice: "CSV"}, {Choice: "JSON"}}},
		{Ask: "Include failed runs?", Pick: "B", Options: []contract.Option{{Choice: "Yes"}, {Choice: "No"}}},
	}
	head := "The lead's answers for the planner:\n\n"
	for _, tt := range []struct {
		name    string
		as      []LeadAnswer
		note    string
		want    string
		wantErr string
	}{
		{"options", []LeadAnswer{{Choice: "B"}, {Choice: "ok"}}, "", head + "1. CSV or JSON?\n   B) JSON\n2. Include failed runs?\n   OK, as you recommend: No\n", ""},
		{"words and a skip", []LeadAnswer{{Text: " Both, CSV first "}, {}}, "Keep it small.", head + "1. CSV or JSON?\n   Both, CSV first\n\nKeep it small.\n", ""},
		{"only a note", nil, "Split it per command.", head + "Split it per command.\n", ""},
		{"nothing", []LeadAnswer{{}, {}}, " ", "", "answer a question"},
		{"no such option", []LeadAnswer{{Choice: "C"}}, "", "", "no option C"},
		{"too many", []LeadAnswer{{}, {}, {}}, "", "", "3 answers to 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReplanAnswer(qs, tt.as, tt.note)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("got %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("got %q, %v\nwant %q", got, err, tt.want)
			}
		})
	}
}

func TestSignal(t *testing.T) {
	ready := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s"}}
	with := func(b beadtype.Bead, labels ...string) beadtype.Bead {
		b.Labels = append(slices.Clone(b.Labels), labels...)
		return b
	}
	asked := func(n int, failed string) beadtype.Bead {
		qs := make([]contract.Question, n)
		raw, _ := json.Marshal(State{V: StateVersion, Planning: qs, ReplanFailed: failed})
		return beadtype.Bead{Status: "open", Metadata: map[string]json.RawMessage{beadtype.MetaKey: raw}}
	}
	for _, tt := range []struct {
		name         string
		b            beadtype.Bead
		col          string
		signal, tone string
		needs        bool
	}{
		{"ready", ready, ColBacklog, "Ready", ToneAct, true},
		{"ready with a risk", with(ready, beadtype.AllowWorkflows), ColBacklog, "Ready · 1 risk", ToneAct, true},
		{"two questions", asked(2, ""), ColBacklog, "2 questions", ToneAsk, true},
		{"one question", asked(1, ""), ColBacklog, "1 question", ToneAsk, true},
		{"with the planner", with(asked(1, ""), beadtype.Replan), ColBacklog, "With the planner", ToneQuiet, false},
		{"replan failed", asked(1, "it timed out"), ColBacklog, "Replan failed", ToneAlarm, true},
		{"filed, nothing asked", beadtype.Bead{Status: "open"}, ColBacklog, "Not planned", ToneQuiet, false},
		{"parked", beadtype.Bead{Status: "deferred"}, ColBacklog, "Parked", ToneQuiet, false},
		{"selected", with(ready, beadtype.StageImplement), ColSelected, "", "", false},
		{"implementing", func() beadtype.Bead { b := with(ready, beadtype.StageImplement); b.Assignee = "run-1"; return b }(), ColBuilding, "Implementing", ToneQuiet, false},
		{"in CI", with(ready, beadtype.StageCI), ColBuilding, "In CI", ToneQuiet, false},
		{"waits on the lead in review", with(ready, beadtype.StageReview, beadtype.NeedsHuman), ColBuilding, "Answer needed", ToneAlarm, true},
		{"dropping beats waiting", with(ready, beadtype.StageReview, beadtype.NeedsHuman, beadtype.DropRequested), ColBuilding, "Dropping", ToneQuiet, false},
		{"done", func() beadtype.Bead { b := ready; b.Status = "closed"; return b }(), ColDone, "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := Board(&tt.b, tt.col)
			if v.Signal != tt.signal || v.Tone != tt.tone || v.Needs != tt.needs {
				t.Errorf("signal %q %q %v, want %q %q %v", v.Signal, v.Tone, v.Needs, tt.signal, tt.tone, tt.needs)
			}
		})
	}
}

func TestPlanSend(t *testing.T) {
	format := contract.Question{Ask: "CSV or JSON?", Pick: "A", Options: []contract.Option{{Choice: "CSV"}, {Choice: "JSON"}}}
	done := contract.Question{Ask: "Done by #143?", Pick: "A", Options: []contract.Option{
		{Choice: "Close it", Then: contract.ThenClose}, {Choice: "Plan it again"}}}
	later := contract.Question{Ask: "Codex plan yet?", Pick: "A", Options: []contract.Option{
		{Choice: "Keep it parked", Then: contract.ThenPark}, {Choice: "Make it ready"}}}
	for _, tt := range []struct {
		name    string
		qs      []contract.Question
		as      []LeadAnswer
		note    string
		rounds  int
		then    string
		why     string
		answer  bool
		wantErr string
	}{
		{"an answer goes to the planner", []contract.Question{format}, []LeadAnswer{{Choice: "B"}}, "", 0, "", "", true, ""},
		{"OK on a close closes", []contract.Question{done}, []LeadAnswer{{Choice: "ok"}}, "", 0, contract.ThenClose, "Close it", false, ""},
		{"the other option plans", []contract.Question{done}, []LeadAnswer{{Choice: "B"}}, "", 0, "", "", true, ""},
		{"park", []contract.Question{later, format}, []LeadAnswer{{Choice: "A"}, {Choice: "B"}}, "", 0, contract.ThenPark, "Keep it parked", false, ""},
		{"close wins over park", []contract.Question{later, done}, []LeadAnswer{{Choice: "A"}, {Choice: "A"}}, "", 0, contract.ThenClose, "Close it", false, ""},
		{"park past the round cap", []contract.Question{later}, []LeadAnswer{{Choice: "A"}}, "", 2, contract.ThenPark, "Keep it parked", false, ""},
		{"no questions, nothing to add", nil, nil, "", 0, "", "", false, ""},
		{"no questions, nothing to add, past the cap", nil, nil, "", 2, "", "", false, ""},
		{"a third round", []contract.Question{format}, []LeadAnswer{{Choice: "B"}}, "", 2, "", "", false, "asked 2 times"},
		{"a note past the cap", nil, nil, "Split it.", 2, "", "", false, "asked 2 times"},
		{"nothing answered", []contract.Question{format}, []LeadAnswer{{}}, "", 0, "", "", false, "answer a question"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PlanSend(tt.qs, tt.as, tt.note, tt.rounds)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("err %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got.Then != tt.then || got.Why != tt.why || (got.Answer != "") != tt.answer {
				t.Errorf("got %+v, %v; want then %q why %q answer %v", got, err, tt.then, tt.why, tt.answer)
			}
		})
	}
}
