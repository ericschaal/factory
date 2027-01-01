package pipeline

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

func TestReplanNowPossible(t *testing.T) {
	for _, c := range []struct {
		name string
		now  ReplanNow
		want bool
	}{
		{"available", ReplanNow{FreeSlot: true}, true},
		{"paused or limited", ReplanNow{FreeSlot: true, Paused: true}, false},
		{"no free slot", ReplanNow{}, false},
		{"already planning", ReplanNow{FreeSlot: true, Planning: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.now.Possible(); got != c.want {
				t.Errorf("Possible = %t, want %t", got, c.want)
			}
		})
	}
}

func TestNextReplan(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 7, h, 0, 0, 0, time.UTC) }
	lead := beadtype.Bead{ID: "lead", UpdatedAt: at(3)}
	older := beadtype.Bead{ID: "older", UpdatedAt: at(2)}
	sent := beadtype.Bead{ID: "sent", UpdatedAt: at(1), Labels: []string{RefineSent}}
	pending := beadtype.Bead{ID: "pending", UpdatedAt: at(0), Labels: []string{PlanEditPending}}
	cases := []struct {
		name    string
		waiting []beadtype.Bead
		want    string
	}{
		{"empty", nil, ""},
		{"only pending edits", []beadtype.Bead{pending}, ""},
		{"older edit pending", []beadtype.Bead{pending, lead}, "lead"},
		{"the oldest first", []beadtype.Bead{lead, older}, "older"},
		{"the lead's before refinement's", []beadtype.Bead{sent, lead}, "lead"},
		{"refinement's alone", []beadtype.Bead{sent}, "sent"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := slices.Clone(c.waiting)
			got, ok := NextReplan(c.waiting)
			if got.ID != c.want || ok != (c.want != "") {
				t.Errorf("NextReplan = (%q, %t), want (%q, %t)", got.ID, ok, c.want, c.want != "")
			}
			if !reflect.DeepEqual(c.waiting, before) {
				t.Error("NextReplan changed the waiting list")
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
		{"queued", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, "it is queued or being built"},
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

func TestPlanSendRetry(t *testing.T) {
	qs := []contract.Question{{Ask: "Which format?"}}
	for _, tt := range []struct {
		name    string
		state   State
		answers []LeadAnswer
		note    string
		want    Send
		wantErr string
	}{
		{
			name:  "resend kept answer",
			state: State{Planning: qs, ReplanFailed: "timeout", Answer: "CSV"},
			note:  " \t\n",
			want:  Send{Retry: true},
		},
		{
			name:  "resend at the round limit",
			state: State{Planning: qs, ReplanFailed: "timeout", Answer: "CSV", PlanRounds: contract.MaxPlanRounds},
			note:  " \t\n",
			want:  Send{Retry: true},
		},
		{
			name:    "new answer",
			state:   State{Planning: qs, ReplanFailed: "timeout", Answer: "CSV"},
			answers: []LeadAnswer{{Text: "JSON"}},
			want:    Send{Answer: "The lead's answers for the planner:\n\n1. Which format?\n   JSON\n"},
		},
		{
			name:    "new note at the round limit",
			state:   State{Planning: qs, ReplanFailed: "timeout", Answer: "CSV", PlanRounds: contract.MaxPlanRounds},
			note:    " Split it. ",
			wantErr: "times already",
		},
		{
			name:    "no kept answer",
			state:   State{Planning: qs, ReplanFailed: "timeout"},
			wantErr: "answer a question",
		},
		{
			name:    "no prior failure",
			state:   State{Planning: qs, Answer: "CSV"},
			wantErr: "answer a question",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PlanSend(tt.state, tt.answers, tt.note)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("got %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func TestPlanSend(t *testing.T) {
	format := contract.Question{Ask: "CSV or JSON?", Pick: "A", Options: []contract.Option{{Choice: "CSV"}, {Choice: "JSON"}}}
	done := contract.Question{Ask: "Done by #143?", Pick: "A", Options: []contract.Option{
		{Choice: "Close it", Then: contract.ThenClose}, {Choice: "Plan it again"}}}
	later := contract.Question{Ask: "Codex plan yet?", Pick: "A", Options: []contract.Option{
		{Choice: "Leave it for later", Then: contract.ThenPark}, {Choice: "Make it ready"}}}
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
		{"park", []contract.Question{later, format}, []LeadAnswer{{Choice: "A"}, {Choice: "B"}}, "", 0, contract.ThenPark, "Leave it for later", false, ""},
		{"close wins over park", []contract.Question{later, done}, []LeadAnswer{{Choice: "A"}, {Choice: "A"}}, "", 0, contract.ThenClose, "Close it", false, ""},
		{"park past the round cap", []contract.Question{later}, []LeadAnswer{{Choice: "A"}}, "", 2, contract.ThenPark, "Leave it for later", false, ""},
		{"no questions, nothing to add", nil, nil, "", 0, "", "", false, ""},
		{"no questions, nothing to add, past the cap", nil, nil, "", 2, "", "", false, ""},
		{"a third round", []contract.Question{format}, []LeadAnswer{{Choice: "B"}}, "", 2, "", "", false, "asked 2 times"},
		{"a note past the cap", nil, nil, "Split it.", 2, "", "", false, "asked 2 times"},
		{"nothing answered", []contract.Question{format}, []LeadAnswer{{}}, "", 0, "", "", false, "answer a question"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PlanSend(State{Planning: tt.qs, PlanRounds: tt.rounds}, tt.as, tt.note)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("err %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got.Retry || got.Then != tt.then || got.Why != tt.why || (got.Answer != "") != tt.answer {
				t.Errorf("got %+v, %v; want then %q why %q answer %v", got, err, tt.then, tt.why, tt.answer)
			}
		})
	}
}

func TestFamily(t *testing.T) {
	all := []beadtype.Bead{
		{ID: "e-1", Title: "History"},
		{ID: "b-1", Title: "Export run history", Parent: "e-1"},
		{ID: "b-2", Title: "Show history", Parent: "e-1", Status: beadtype.StatusClosed},
		{ID: "b-1.1", Title: "Export as CSV", Parent: "b-1", Status: beadtype.StatusClosed},
		{ID: "b-1.2", Title: "Export as JSON", Parent: "b-1", Status: "open"},
		{ID: "x-1", Title: "Unrelated"},
	}
	for name, tc := range map[string]struct {
		bead               beadtype.Bead
		epic               string
		siblings, children []string
	}{
		"in an epic, with an open and a closed child": {bead: all[1], epic: "e-1 — History",
			siblings: []string{"b-2 — Show history (closed)"}, children: []string{"b-1.1 — Export as CSV (closed)", "b-1.2 — Export as JSON"}},
		"no epic, with children": {bead: beadtype.Bead{ID: "e-1", Title: "History"},
			children: []string{"b-1 — Export run history", "b-2 — Show history (closed)"}},
		"with several siblings": {bead: beadtype.Bead{ID: "b-3", Title: "Prune history", Parent: "e-1"}, epic: "e-1 — History",
			siblings: []string{"b-1 — Export run history", "b-2 — Show history (closed)"}},
		"neither": {bead: all[5]},
	} {
		t.Run(name, func(t *testing.T) {
			epic, siblings, children := Family(&tc.bead, all)
			if epic != tc.epic || !slices.Equal(siblings, tc.siblings) || !slices.Equal(children, tc.children) {
				t.Errorf("Family: epic %q, siblings %q, children %q; want %q, %q, %q", epic, siblings, children, tc.epic, tc.siblings, tc.children)
			}
		})
	}
}

func TestEndReplan(t *testing.T) {
	t.Parallel()
	limit := fmt.Errorf("turn: %w", &agentrun.LimitError{Line: "limit reached"})
	long := "the planner's plan did not hold:\n" + strings.Repeat("x", 300)
	limited := ReplanOutcome{Detail: "usage limit", Stop: events.StopUsageLimit}
	for _, tt := range []struct {
		name     string
		failure  string
		err      error
		canceled bool
		want     ReplanOutcome
	}{
		{"usage limit", "", limit, false, limited},
		{"usage limit precedes a failure", "its plan could not be filed", limit, false, limited},
		{"usage limit precedes a shutdown", "the dispatcher stopped", limit, true, limited},
		{"applied", "", nil, false, ReplanOutcome{Detail: "replanned"}},
		{"applied during a shutdown", "", nil, true, ReplanOutcome{Detail: "replanned"}},
		{"failed during a shutdown", "the dispatcher stopped", nil, true, ReplanOutcome{Detail: "interrupted", Stop: events.StopInterrupted}},
		{"failed", "no plan", errors.New("exit status 1"), false, ReplanOutcome{Detail: "failed: no plan", RecordFailure: true}},
		{"failed with a long reason", long, nil, false, ReplanOutcome{Detail: "failed: " + OneLine(long, 200), RecordFailure: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, isLimit := errors.AsType[*agentrun.LimitError](tt.err)
			if got := EndReplan(tt.failure, isLimit, tt.canceled); got != tt.want {
				t.Errorf("EndReplan(%q, %t, %t) = %+v, want %+v", tt.failure, isLimit, tt.canceled, got, tt.want)
			}
		})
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
