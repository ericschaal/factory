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
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ready := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s", beadtype.AllowWorkflows}}
	v := Board(&ready, ColBacklog, now)
	if !v.Selectable || v.Seen != Hash(&ready) || v.Size != "s" || len(v.Risks) != 1 || v.NotWhy != "" {
		t.Errorf("ready bead: %+v", v)
	}
	edited := ready
	edited.Design = "x.go"
	if v := Board(&edited, ColBacklog, now); v.Selectable || v.Seen != "" || !strings.Contains(v.NotWhy, "out of scope") {
		t.Errorf("a ready bead edited below the bar: %+v", v)
	}
	filed := beadtype.Bead{ID: "b-2", Status: "open"}
	if v := Board(&filed, ColBacklog, now); v.Selectable || v.NotWhy != "" {
		t.Errorf("a bead filed for more planning: %+v", v)
	}
	staged := ready
	staged.Labels = append(slices.Clone(ready.Labels), beadtype.StageImplement)
	if v := Board(&staged, ColSelected, now); v.Selectable {
		t.Errorf("a selected bead is selectable: %+v", v)
	}
	stale := beadtype.Bead{ID: "b-3", Title: "Old follow-up", Status: "deferred", Description: "details", UpdatedAt: now.Add(-StaleParkedFor)}
	if v := Board(&stale, ColBacklog, now); !v.StaleParked || v.Seen != Hash(&stale) || v.Owner != OwnerParked || v.Needs {
		t.Errorf("stale parked bead: %+v", v)
	}
	fresh := stale
	fresh.UpdatedAt = now.Add(-StaleParkedFor + time.Second)
	if v := Board(&fresh, ColBacklog, now); v.StaleParked || v.Seen != "" {
		t.Errorf("fresh parked bead: %+v", v)
	}
	unreadable := stale
	unreadable.Metadata = map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":99}`)}
	if v := Board(&unreadable, ColBacklog, now); v.StaleParked || v.Seen != "" {
		t.Errorf("stale parked bead with unreadable state: %+v", v)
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
			d := Detail(&b, ColBacklog, tt.s, time.Time{}, func(string) string { return "" })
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
			d := Detail(&tt.b, ColBuilding, tt.s, time.Time{}, title)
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
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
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
		{"ready, not shaped", ready, ColBacklog, "Being shaped", ToneQuiet, false},
		{"ready with a risk, not shaped", with(ready, beadtype.AllowWorkflows), ColBacklog, "Being shaped", ToneQuiet, false},
		{"shaped", with(ready, Refined), ColBacklog, "Joins the queue", ToneQuiet, false},
		{"shaped with a risk", with(ready, Refined, beadtype.AllowWorkflows), ColBacklog, "Ready · 1 risk", ToneAct, true},
		{"two questions", asked(2, ""), ColBacklog, "2 questions", ToneAsk, true},
		{"one question", asked(1, ""), ColBacklog, "1 question", ToneAsk, true},
		{"with the planner", with(asked(1, ""), beadtype.Replan), ColBacklog, "With the planner", ToneQuiet, false},
		{"replan failed", asked(1, "it timed out"), ColBacklog, "Replan failed", ToneAlarm, true},
		{"filed, nothing asked", beadtype.Bead{Status: "open"}, ColBacklog, "Not planned", ToneQuiet, false},
		{"parked", beadtype.Bead{Status: "deferred"}, ColBacklog, "Parked", ToneQuiet, false},
		{"stale parked", beadtype.Bead{Status: "deferred", UpdatedAt: now.Add(-StaleParkedFor)}, ColBacklog, "Parked · 2+ weeks", ToneQuiet, false},
		{"stale parked dropping", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.DropRequested}, UpdatedAt: now.Add(-StaleParkedFor)}, ColBacklog, "Dropping", ToneQuiet, false},
		{"selected", with(ready, beadtype.StageImplement), ColSelected, "", "", false},
		{"implementing", func() beadtype.Bead { b := with(ready, beadtype.StageImplement); b.Assignee = "run-1"; return b }(), ColBuilding, "Implementing", ToneQuiet, false},
		{"in CI", with(ready, beadtype.StageCI), ColBuilding, "In CI", ToneQuiet, false},
		{"waits on the lead in review", with(ready, beadtype.StageReview, beadtype.NeedsHuman), ColBuilding, "Answer needed", ToneAlarm, true},
		{"dropping beats waiting", with(ready, beadtype.StageReview, beadtype.NeedsHuman, beadtype.DropRequested), ColBuilding, "Dropping", ToneQuiet, false},
		{"done", func() beadtype.Bead { b := ready; b.Status = "closed"; return b }(), ColDone, "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := Board(&tt.b, tt.col, now)
			if v.Signal != tt.signal || v.Tone != tt.tone || v.Needs != tt.needs {
				t.Errorf("signal %q %q %v, want %q %q %v", v.Signal, v.Tone, v.Needs, tt.signal, tt.tone, tt.needs)
			}
		})
	}
}

// A drop that failed is the lead's to look at, not a quiet Dropping.
func TestSignalDropFailed(t *testing.T) {
	b := beadtype.Bead{Status: "open", Labels: []string{beadtype.DropRequested}}
	v := Board(&b, ColBacklog, time.Now())
	v.DropFailed = true
	if s, tone, needs := Signal(&b, v); s != "Drop failed" || tone != ToneAlarm || !needs {
		t.Errorf("signal %q %q %v, want Drop failed, alarm, needs", s, tone, needs)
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

func TestBoardDepsLinks(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	dep := func(id string) beadtype.Dep { return beadtype.Dep{DependsOn: id, Type: "blocks"} }
	all := []beadtype.Bead{
		{ID: "epic", Title: "Epic", Type: "epic", Status: beadtype.StatusOpen},
		{ID: "closed-blocker", Title: "Already done", Type: "task", Status: beadtype.StatusClosed, UpdatedAt: t0},
		{ID: "a", Title: "Schema", Type: "task", Status: beadtype.StatusInProgress, Parent: "epic", Priority: 2, CreatedAt: t0,
			Labels:       []string{beadtype.StageImplement},
			Assignee:     "run-1",
			Dependencies: []beadtype.Dep{{DependsOn: "epic", Type: "parent-child"}, dep("closed-blocker")}},
		{ID: "b", Title: "API", Type: "task", Status: beadtype.StatusOpen, Parent: "epic", Priority: 2, CreatedAt: t0.Add(time.Hour),
			Dependencies: []beadtype.Dep{dep("a"), dep("a"), dep("closed-blocker"), {DependsOn: "epic", Type: "blocks"}, {DependsOn: "a", Type: "discovered-from"}}},
		{ID: "c", Title: "UI", Type: "task", Status: beadtype.StatusOpen, Priority: 1, CreatedAt: t0.Add(2 * time.Hour),
			Dependencies: []beadtype.Dep{dep("a"), dep("b")}},
		{ID: "closed-dep", Title: "Dropped follow-up", Type: "task", Status: beadtype.StatusClosed, UpdatedAt: t0,
			Dependencies: []beadtype.Dep{dep("a"), dep("b")}},
		{ID: "d", Title: "Standalone", Type: "task", Status: beadtype.StatusOpen, Priority: 3, CreatedAt: t0.Add(3 * time.Hour)},
		{ID: "dropping", Title: "Being dropped", Type: "task", Status: beadtype.StatusOpen, Priority: 2, CreatedAt: t0,
			Labels: []string{beadtype.DropRequested}, Dependencies: []beadtype.Dep{dep("d")}},
		{ID: "e", Title: "Waits on a dropping bead", Type: "task", Status: beadtype.StatusOpen, Priority: 2, CreatedAt: t0,
			Dependencies: []beadtype.Dep{dep("dropping")}},
	}
	var board []BoardBead
	for i := range all {
		col := Column(&all[i], t0)
		if col == "" {
			continue
		}
		board = append(board, Board(&all[i], col, t0))
	}
	got := BoardDeps(board, all)
	byID := map[string]BoardBead{}
	for _, b := range got {
		byID[b.ID] = b
	}
	for _, tt := range []struct {
		name    string
		id      string
		waitsOn []Ref
		unlocks []Ref
	}{
		{"building bead ignores closed blocker and closed dependent", "a", nil, []Ref{{ID: "c", Title: "UI"}, {ID: "b", Title: "API"}}},
		{"middle bead deduplicates and ignores closed, parent, and non-blocks", "b", []Ref{{ID: "a", Title: "Schema"}}, []Ref{{ID: "c", Title: "UI"}}},
		{"leaf waits on two open beads", "c", []Ref{{ID: "a", Title: "Schema"}, {ID: "b", Title: "API"}}, nil},
		{"standalone unlocks no bead being dropped", "d", nil, nil},
		{"bead being dropped waits on nothing", "dropping", nil, nil},
		{"nothing waits on a bead being dropped", "e", nil, nil},
		{"closed bead has no links", "closed-blocker", nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := byID[tt.id]
			if !slices.Equal(b.WaitsOn, tt.waitsOn) {
				t.Errorf("%s WaitsOn = %+v, want %+v", tt.id, b.WaitsOn, tt.waitsOn)
			}
			if !slices.Equal(b.Unlocks, tt.unlocks) {
				t.Errorf("%s Unlocks = %+v, want %+v", tt.id, b.Unlocks, tt.unlocks)
			}
			w, u := BeadLinks(tt.id, all)
			if !slices.Equal(w, tt.waitsOn) || !slices.Equal(u, tt.unlocks) {
				t.Errorf("BeadLinks(%s) = (%+v, %+v), want (%+v, %+v)", tt.id, w, u, tt.waitsOn, tt.unlocks)
			}
		})
	}
}

func TestBoardDepsRanking(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	dep := func(id string) beadtype.Dep { return beadtype.Dep{DependsOn: id, Type: "blocks"} }
	ready := func(id string, prio int, age time.Duration, deps ...beadtype.Dep) beadtype.Bead {
		return beadtype.Bead{
			ID: id, Title: id, Type: "task", Status: beadtype.StatusOpen, Priority: prio,
			CreatedAt: t0.Add(age), AcceptanceCriteria: "- [ ] tested", Design: "x.go. Out of scope: y.",
			Labels: []string{beadtype.Ready, "size:s"}, Dependencies: deps,
		}
	}
	unplanned := func(id string, deps ...beadtype.Dep) beadtype.Bead {
		return beadtype.Bead{ID: id, Title: id, Type: "task", Status: beadtype.StatusOpen, Priority: 1, CreatedAt: t0, Dependencies: deps}
	}

	for _, tt := range []struct {
		name      string
		all       []beadtype.Bead
		wantOrder []string // selectable IDs in rank order (first is Next)
	}{
		{
			name: "priority beats unlocks and age",
			all: []beadtype.Bead{
				ready("p2-old-unlocks", 2, 0),
				unplanned("waiter-1", dep("p2-old-unlocks")),
				unplanned("waiter-2", dep("p2-old-unlocks")),
				ready("p1-new", 1, 5*time.Hour),
			},
			wantOrder: []string{"p1-new", "p2-old-unlocks"},
		},
		{
			name: "more open beads waiting on it beats age at same priority",
			all: []beadtype.Bead{
				ready("older-no-waiters", 2, 0),
				ready("newer-two-waiters", 2, 3*time.Hour),
				ready("middle-one-waiter", 2, time.Hour),
				unplanned("w1", dep("newer-two-waiters")),
				unplanned("w2", dep("newer-two-waiters")),
				unplanned("w3", dep("middle-one-waiter")),
				// Closed waiter must not count toward unlocks.
				{ID: "closed-w", Title: "done", Type: "task", Status: beadtype.StatusClosed, Dependencies: []beadtype.Dep{dep("older-no-waiters")}},
			},
			wantOrder: []string{"newer-two-waiters", "middle-one-waiter", "older-no-waiters"},
		},
		{
			name: "oldest wins when priority and unlocks tie",
			all: []beadtype.Bead{
				ready("newest", 2, 3*time.Hour),
				ready("oldest", 2, 0),
				ready("middle", 2, time.Hour),
			},
			wantOrder: []string{"oldest", "middle", "newest"},
		},
		{
			name: "unblocked beats blocked even with lower priority number",
			all: []beadtype.Bead{
				ready("blocker-p3", 3, 2*time.Hour),
				ready("blocked-p1", 1, 0, dep("blocker-p3")),
			},
			wantOrder: []string{"blocker-p3", "blocked-p1"},
		},
		{
			name: "all selectable beads blocked still picks one Next",
			all: []beadtype.Bead{
				{ID: "in-flight", Title: "Building", Type: "task", Status: beadtype.StatusInProgress, Assignee: "run-1", Labels: []string{beadtype.StageImplement}},
				ready("p2", 2, 0, dep("in-flight")),
				ready("p1", 1, time.Hour, dep("in-flight")),
			},
			wantOrder: []string{"p1", "p2"},
		},
		{
			name: "no selectable beads marks none Next",
			all: []beadtype.Bead{
				unplanned("u1"),
				{ID: "selected", Title: "Selected", Type: "task", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageImplement}},
			},
			wantOrder: nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var board []BoardBead
			for i := range tt.all {
				if col := Column(&tt.all[i], t0); col != "" {
					board = append(board, Board(&tt.all[i], col, t0))
				}
			}
			got := BoardDeps(board, tt.all)
			var ranked []BoardBead
			var nexts []string
			for _, b := range got {
				if b.Next {
					nexts = append(nexts, b.ID)
				}
				if b.Rank > 0 {
					ranked = append(ranked, b)
				}
			}
			slices.SortFunc(ranked, func(a, b BoardBead) int { return a.Rank - b.Rank })
			var gotOrder []string
			for i, b := range ranked {
				if b.Rank != i+1 {
					t.Errorf("rank gap: %s has rank %d, want %d", b.ID, b.Rank, i+1)
				}
				gotOrder = append(gotOrder, b.ID)
			}
			if !slices.Equal(gotOrder, tt.wantOrder) {
				t.Errorf("order = %v, want %v", gotOrder, tt.wantOrder)
			}
			var wantNext []string
			if len(tt.wantOrder) > 0 {
				wantNext = tt.wantOrder[:1]
			}
			if !slices.Equal(nexts, wantNext) {
				t.Errorf("next = %v, want %v", nexts, wantNext)
			}
		})
	}
}

func TestRankBoard(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	sel := func(id string, prio int, age time.Duration, unlocks int, blocked bool) BoardBead {
		b := BoardBead{ID: id, Column: ColBacklog, Selectable: true, Priority: prio, Created: t0.Add(age)}
		for range unlocks {
			b.Unlocks = append(b.Unlocks, Ref{ID: "u"})
		}
		if blocked {
			b.WaitsOn = []Ref{{ID: "pre"}}
		}
		return b
	}
	for _, tt := range []struct {
		name      string
		repos     [][]BoardBead
		wantOrder []string // "repoIndex/id" in board-wide rank order
	}{
		{
			name: "priority across repos",
			repos: [][]BoardBead{
				{sel("a-1", 2, 0, 2, false)},
				{sel("b-1", 1, time.Hour, 0, false)},
			},
			wantOrder: []string{"1/b-1", "0/a-1"},
		},
		{
			name: "unlocks then age across repos",
			repos: [][]BoardBead{
				{sel("old", 2, 0, 0, false), sel("unlocks-one", 2, 2*time.Hour, 1, false)},
				{sel("newer", 2, time.Hour, 0, false), sel("unlocks-two", 2, 3*time.Hour, 2, false)},
			},
			wantOrder: []string{"1/unlocks-two", "0/unlocks-one", "0/old", "1/newer"},
		},
		{
			name: "unblocked beats blocked across repos",
			repos: [][]BoardBead{
				{sel("blocked-p1", 1, 0, 1, true)},
				{sel("open-p3", 3, time.Hour, 0, false)},
			},
			wantOrder: []string{"1/open-p3", "0/blocked-p1"},
		},
		{
			name: "identical tie breaks by repo order",
			repos: [][]BoardBead{
				{sel("same", 2, 0, 0, false)},
				{sel("same", 2, 0, 0, false)},
			},
			wantOrder: []string{"0/same", "1/same"},
		},
		{
			name: "non-selectable and other columns unranked",
			repos: [][]BoardBead{
				{{ID: "u", Column: ColBacklog}, {ID: "s", Column: ColSelected, Selectable: true}},
				{},
			},
			wantOrder: nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := RankBoard(tt.repos)
			type entry struct {
				key  string
				rank int
			}
			var ranked []entry
			var nexts []string
			for r, bs := range got {
				for _, b := range bs {
					k := string(rune('0'+r)) + "/" + b.ID
					if b.Next {
						nexts = append(nexts, k)
					}
					if b.Rank > 0 {
						ranked = append(ranked, entry{k, b.Rank})
					}
				}
			}
			slices.SortFunc(ranked, func(a, b entry) int { return a.rank - b.rank })
			var gotOrder []string
			for i, e := range ranked {
				if e.rank != i+1 {
					t.Errorf("rank gap: %s has rank %d, want %d", e.key, e.rank, i+1)
				}
				gotOrder = append(gotOrder, e.key)
			}
			if !slices.Equal(gotOrder, tt.wantOrder) {
				t.Errorf("order = %v, want %v", gotOrder, tt.wantOrder)
			}
			var wantNext []string
			if len(tt.wantOrder) > 0 {
				wantNext = tt.wantOrder[:1]
			}
			if !slices.Equal(nexts, wantNext) {
				t.Errorf("next = %v, want %v", nexts, wantNext)
			}
		})
	}
}
