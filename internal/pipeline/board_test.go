package pipeline

import (
	"encoding/json"
	"fmt"
	"maps"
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
	ready := beadtype.Bead{Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s"}}
	with := func(b beadtype.Bead, f func(*beadtype.Bead)) beadtype.Bead {
		b.Labels = slices.Clone(b.Labels)
		f(&b)
		return b
	}
	label := func(ls ...string) func(*beadtype.Bead) {
		return func(b *beadtype.Bead) { b.Labels = append(b.Labels, ls...) }
	}
	shaped := with(ready, label(Refined))
	asks := []contract.Question{{Ask: "?"}}
	for _, tt := range []struct {
		name       string
		b          beadtype.Bead
		s          State
		dropFailed bool
		want       string
	}{
		{"filed", beadtype.Bead{Status: "open"}, State{}, false, ColShaping},
		{"ready from the planner", ready, State{}, false, ColShaping},
		{"with the planner", beadtype.Bead{Status: "open", Labels: []string{beadtype.Replan}}, State{}, false, ColShaping},
		{"the planner asks", beadtype.Bead{Status: "open"}, State{Planning: asks}, false, ColNeedsYou},
		{"a replan failed", beadtype.Bead{Status: "open"}, State{ReplanFailed: "timed out"}, false, ColNeedsYou},
		{"shaped, waits for room", shaped, State{}, false, ColLater},
		{"shaped, risks approved", with(shaped, label("risk:security", "approved:security")), State{}, false, ColLater},
		{"shaped with a risk", with(shaped, label("risk:security")), State{}, false, ColNeedsYou},
		{"shaped, adopts a branch", with(shaped, label("adopt:feature")), State{}, false, ColNeedsYou},
		{"shaped, below the bar", with(shaped, func(b *beadtype.Bead) { b.Design = "x.go" }), State{}, false, ColNeedsYou},
		{"you said not now", with(shaped, func(b *beadtype.Bead) { b.Status = "deferred"; b.Labels = append(b.Labels, beadtype.SetAside) }), State{}, false, ColLater},
		{"set aside by refinement", beadtype.Bead{Status: "deferred"}, State{}, false, ColLater},
		{"queued", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, State{}, false, ColQueued},
		{"a run holds it", beadtype.Bead{Status: "in_progress", Assignee: "run-1", Labels: []string{beadtype.StageImplement}}, State{}, false, ColBuilding},
		{"sent back for changes", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageChanges}}, State{}, false, ColBuilding},
		{"ci", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI}}, State{}, false, ColBuilding},
		{"review", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageReview}}, State{}, false, ColBuilding},
		{"merge, waiting on the lead", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageMerge, beadtype.NeedsHuman}}, State{}, false, ColNeedsYou},
		{"a drop failed", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI, beadtype.DropRequested}}, State{}, true, ColNeedsYou},
		{"closed today", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-time.Hour)}, State{}, false, ColDone},
		{"closed long ago", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-DoneFor - time.Hour)}, State{}, false, ""},
		{"closed long ago, updated since", beadtype.Bead{Status: "closed", ClosedAt: now.Add(-DoneFor - time.Hour), UpdatedAt: now}, State{}, false, ""},
		{"closed today, updated since", beadtype.Bead{Status: "closed", ClosedAt: now.Add(-time.Hour), UpdatedAt: now}, State{}, false, ColDone},
		{"epic", beadtype.Bead{Status: "open", Type: "epic"}, State{}, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Column(&tt.b, tt.s, tt.dropFailed, now); got != tt.want {
				t.Errorf("Column = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBoard(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ready := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s", beadtype.AllowWorkflows}}
	v := Board(&ready, ColShaping, now)
	if !v.MeetsBar || v.Seen != Hash(&ready) || v.Size != "s" || len(v.Risks) != 1 || v.NotWhy != "" {
		t.Errorf("ready bead: %+v", v)
	}
	if !v.CanQueue || !v.ShapeFirst || !v.CanLater {
		t.Errorf("a bead being shaped: queue %v, shape first %v, not now %v; want Queue it to shape it first, and not now", v.CanQueue, v.ShapeFirst, v.CanLater)
	}
	shaped := ready
	shaped.Labels = []string{beadtype.Ready, "size:s", Refined}
	if v := Board(&shaped, ColLater, now); !v.CanQueue || !v.CanLater {
		t.Errorf("a shaped bead waiting for room: queue %v, not now %v; want both", v.CanQueue, v.CanLater)
	}
	risky := ready
	risky.Labels = append(slices.Clone(shaped.Labels), "risk:security")
	if v := Board(&risky, ColNeedsYou, now); v.CanQueue || len(v.ToApprove) != 1 || !v.CanLater {
		t.Errorf("a shaped bead with a risk: %+v; want approve, not queue", v)
	}
	// Not now on it: in Later, Queue it allows the risk; no Approve first.
	later := risky
	later.Status, later.Labels = "deferred", append(slices.Clone(risky.Labels), beadtype.SetAside)
	if v := Board(&later, ColLater, now); !v.CanQueue || v.CanLater {
		t.Errorf("a risky bead set aside: queue %v, not now %v; want only queue", v.CanQueue, v.CanLater)
	}
	edited := ready
	edited.Design = "x.go"
	if v := Board(&edited, ColShaping, now); v.MeetsBar || !v.ShapeFirst || !strings.Contains(v.NotWhy, "out of scope") {
		t.Errorf("a ready bead edited below the bar: %+v", v)
	}
	filed := beadtype.Bead{ID: "b-2", Status: "open"}
	if v := Board(&filed, ColShaping, now); v.MeetsBar || v.NotWhy != "" {
		t.Errorf("a bead filed for more planning: %+v", v)
	}
	staged := ready
	staged.Labels = append(slices.Clone(ready.Labels), beadtype.StageImplement)
	if v := Board(&staged, ColQueued, now); v.MeetsBar {
		t.Errorf("a queued bead meets the bar: %+v", v)
	}
	stale := beadtype.Bead{ID: "b-3", Title: "Old follow-up", Status: "deferred", Description: "details", UpdatedAt: now.Add(-StaleLaterFor)}
	if v := Board(&stale, ColLater, now); !v.StaleLater || v.Seen != Hash(&stale) || v.Owner != OwnerLater || v.Needs {
		t.Errorf("stale bead in Later: %+v", v)
	}
	fresh := stale
	fresh.UpdatedAt = now.Add(-StaleLaterFor + time.Second)
	if v := Board(&fresh, ColLater, now); v.StaleLater || v.Seen != Hash(&fresh) || !v.CanQueue {
		t.Errorf("fresh bead in Later: %+v; want Queue it, not stale", v)
	}
	unreadable := stale
	unreadable.Metadata = map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":99}`)}
	if v := Board(&unreadable, ColLater, now); v.StaleLater || v.Seen != "" {
		t.Errorf("stale bead in Later with unreadable state: %+v", v)
	}
}

func TestClosedQuestionsAreNotActionable(t *testing.T) {
	now := time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name   string
		labels []string
		state  State
	}{
		{"planner", nil, State{Planning: []contract.Question{{Ask: "Close this?"}}}},
		{"review", []string{beadtype.StageReview, beadtype.NeedsHuman}, State{Question: &contract.Question{Proposal: "Retry?"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := beadtype.Bead{Status: beadtype.StatusClosed, ClosedAt: now, Labels: tt.labels}
			d := Detail(&b, Column(&b, tt.state, false, now), tt.state, now, nil)
			if d.Column != ColNeedsYou || d.Illegal == "" || d.Tone != ToneAlarm {
				t.Errorf("missing lifecycle warning: %+v", d.BoardBead)
			}
			if d.Waiting || d.Question != nil || d.PlanQuestion != nil || d.Questions != 0 || len(d.Planning) != 0 || d.NotReplannable == "" {
				t.Errorf("closed bead still offers an answer: %+v", d)
			}
		})
	}
}

func TestBoardPlanQuestion(t *testing.T) {
	q := contract.Question{Ask: "Which path?", Pick: "B", Options: []contract.Option{
		{Choice: "Take the short path", Consequence: "Arrive sooner"},
		{Choice: "Take the scenic path", Consequence: "See the lake"},
	}}
	for _, tt := range []struct {
		name       string
		questions  []contract.Question
		replanning bool
		planRounds int
		want       bool
	}{
		{name: "none"},
		{name: "before last round", questions: []contract.Question{q}, planRounds: contract.MaxPlanRounds - 1, want: true},
		{name: "last round", questions: []contract.Question{q}, planRounds: contract.MaxPlanRounds},
		{name: "past last round", questions: []contract.Question{q}, planRounds: contract.MaxPlanRounds + 1},
		{name: "two", questions: []contract.Question{q, q}},
		{name: "replanning", questions: []contract.Question{q}, replanning: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			b := beadtype.Bead{ID: "b-1", Status: beadtype.StatusOpen}
			if tt.replanning {
				b.Labels = append(b.Labels, beadtype.Replan)
			}
			s := State{V: StateVersion, Planning: tt.questions, PlanRounds: tt.planRounds}
			raw, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			b.Metadata = map[string]json.RawMessage{beadtype.MetaKey: raw}
			col := Column(&b, s, false, now)
			entry := Board(&b, col, now)
			raw, err = json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			field, ok := wire["planQuestion"]
			if (entry.PlanQuestion != nil) != tt.want || ok != tt.want || entry.Questions != len(tt.questions) {
				t.Fatalf("planQuestion = %s, questions = %d", field, entry.Questions)
			}
			if !tt.want {
				return
			}
			var got BoardQuestion
			if err := json.Unmarshal(field, &got); err != nil {
				t.Fatal(err)
			}
			if got.Ask != q.Ask || got.Pick != "B" || !slices.Equal(got.Options, []BoardOption{
				{Letter: "A", Choice: "Take the short path", Consequence: "Arrive sooner"},
				{Letter: "B", Choice: "Take the scenic path", Consequence: "See the lake"},
			}) {
				t.Errorf("planQuestion = %+v", got)
			}
			if entry.Seen != Hash(&b) {
				t.Errorf("seen = %q, want replan guard %q", entry.Seen, Hash(&b))
			}
		})
	}
}

// Every bead in Later or Shaping may be queued (DecideQueue): a shaped one
// joins the queue now, and one that is not shaped asks for it once it is.
func TestBoardCanQueue(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	shaped := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s", Refined}}
	with := func(b beadtype.Bead, status string, labels ...string) beadtype.Bead {
		b.Status, b.Labels = status, append(slices.Clone(b.Labels), labels...)
		return b
	}
	raw := beadtype.Bead{ID: "b-2", Title: "Raw", Status: "open"}
	ready := shaped
	ready.Labels = []string{beadtype.Ready, "size:s"}
	for _, c := range []struct {
		name       string
		b          beadtype.Bead
		col        string
		want       bool
		setAside   bool
		shaped     bool
		shapeFirst bool
	}{
		{"shaped, waiting for room", shaped, ColLater, true, false, true, false},
		{"shaped, not now", with(shaped, "deferred", beadtype.SetAside), ColLater, true, true, false, false},
		{"ready and refined, deferred", with(shaped, "deferred"), ColLater, true, false, false, false},
		{"not shaped, not now", with(raw, "deferred", beadtype.SetAside), ColLater, true, true, false, true},
		{"not shaped, deferred", with(raw, "deferred"), ColLater, true, false, false, true},
		{"ready below the bar, not now", with(beadtype.Bead{ID: "b-3", Status: "open", Labels: []string{beadtype.Ready}}, "deferred", beadtype.SetAside), ColLater, true, true, false, true},
		{"being shaped", raw, ColShaping, true, false, false, true},
		{"ready, not shaped", ready, ColShaping, true, false, false, true},
		{"queued before shaped", with(raw, "open", QueueRequest), ColShaping, false, false, false, false},
		{"queued before shaped, then deferred", with(raw, "deferred", QueueRequest), ColLater, true, false, false, true},
		{"not shaped, with the planner", with(raw, "deferred", beadtype.SetAside, beadtype.Replan), ColLater, false, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := Board(&c.b, c.col, now)
			if v.CanQueue != c.want {
				t.Errorf("CanQueue = %v, want %v", v.CanQueue, c.want)
			}
			if v.SetAside != c.setAside {
				t.Errorf("SetAside = %v, want %v", v.SetAside, c.setAside)
			}
			if v.ShapeFirst != c.shapeFirst {
				t.Errorf("ShapeFirst = %v, want %v", v.ShapeFirst, c.shapeFirst)
			}
			if v.Shaped != c.shaped {
				t.Errorf("Shaped = %v, want %v", v.Shaped, c.shaped)
			}
			if v.CanQueue && v.Seen != Hash(&c.b) {
				t.Errorf("Seen = %q, want its hash", v.Seen)
			}
		})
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
			d := Detail(&b, ColShaping, tt.s, time.Time{}, func(string) string { return "" })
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

func TestSignal(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ready := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", AcceptanceCriteria: "- [ ] a test", Design: "x.go. Out of scope: y.",
		Labels: []string{beadtype.Ready, "size:s"}}
	staged := beadtype.Bead{ID: "b-1", Title: "T", Status: "open", Labels: []string{Refined, "size:s"}}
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
		signal, tone string
		needs        bool
	}{
		{"ready, not shaped", ready, "", "", false},
		{"ready with a risk, not shaped", with(ready, beadtype.AllowWorkflows), "", "", false},
		{"shaped", with(ready, Refined), "Waits for room", ToneQuiet, false},
		{"shaped with a risk", with(ready, Refined, beadtype.AllowWorkflows), "Approve · 1 risk", ToneAct, true},
		{"shaped with two risks, one approved", with(ready, Refined, "risk:security", "risk:dependency", "approved:security"), "Approve · 1 risk", ToneAct, true},
		{"shaped, adopts a branch", with(ready, Refined, "adopt:feature"), "Queue it to adopt its branch", ToneAct, true},
		{"shaped, below the bar", func() beadtype.Bead { b := with(ready, Refined); b.Design = "x.go"; return b }(), "Spec falls short", ToneAlarm, true},
		{"two questions", asked(2, ""), "2 questions", ToneAsk, true},
		{"one question", asked(1, ""), "1 question", ToneAsk, true},
		{"with the planner", with(asked(0, ""), beadtype.Replan), "With the planner", ToneQuiet, false},
		{"replan failed", asked(1, "it timed out"), "Replan failed", ToneAlarm, true},
		{"filed, nothing asked", beadtype.Bead{Status: "open"}, "", "", false},
		{"you said not now", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.SetAside}}, "You said not now", ToneQuiet, false},
		{"set aside by refinement", beadtype.Bead{Status: "deferred"}, "", "", false},
		{"ready and refined, deferred", func() beadtype.Bead { b := with(ready, Refined); b.Status = "deferred"; return b }(), "", "", false},
		{"stale", beadtype.Bead{Status: "deferred", UpdatedAt: now.Add(-StaleLaterFor)}, "Not now · 2+ weeks", ToneQuiet, false},
		{"stale dropping", beadtype.Bead{Status: "deferred", Labels: []string{beadtype.DropRequested}, UpdatedAt: now.Add(-StaleLaterFor)}, "Dropping", ToneQuiet, false},
		{"queued", with(staged, beadtype.StageImplement), "", "", false},
		{"implementing", func() beadtype.Bead { b := with(staged, beadtype.StageImplement); b.Assignee = "run-1"; return b }(), "Implementing", ToneQuiet, false},
		{"in CI", with(staged, beadtype.StageCI), "In CI", ToneQuiet, false},
		{"waits on the lead in review", func() beadtype.Bead {
			b := with(staged, beadtype.StageReview, beadtype.NeedsHuman)
			b.Status = "blocked"
			return b
		}(), "Answer needed", ToneAlarm, true},
		{"held but open", with(staged, beadtype.StageReview, beadtype.NeedsHuman), "illegal lifecycle: needs-human requires blocked status", ToneAlarm, true},
		{"staged and ready", with(ready, beadtype.StageCI), "illegal lifecycle: a staged bead is outside planning and queueing", ToneAlarm, true},
		{"dropping beats waiting", func() beadtype.Bead {
			b := with(staged, beadtype.StageReview, beadtype.NeedsHuman, beadtype.DropRequested)
			b.Status = "blocked"
			return b
		}(), "Dropping", ToneQuiet, false},
		{"done", func() beadtype.Bead {
			b := with(staged, beadtype.StageMerge)
			b.Status = "closed"
			b.UpdatedAt = now
			return b
		}(), "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, _, _ := LoadState(&tt.b)
			v := Board(&tt.b, Column(&tt.b, s, false, now), now)
			if v.Signal != tt.signal || v.Tone != tt.tone || v.Needs != tt.needs {
				t.Errorf("signal %q %q %v, want %q %q %v", v.Signal, v.Tone, v.Needs, tt.signal, tt.tone, tt.needs)
			}
		})
	}
}

// A bead in a state no move makes, say from a hand edit, waits on the lead
// in Needs you, with Lifecycle's reason; asking to drop it is the way out.
func TestBoardIllegalLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name   string
		b      beadtype.Bead
		col    string
		signal string
	}{
		{"set aside but open", beadtype.Bead{Status: "open", Labels: []string{beadtype.SetAside}}, ColNeedsYou, "illegal lifecycle: set-aside requires deferred status"},
		{"in progress without a stage", beadtype.Bead{Status: "in_progress", Assignee: "run-1"}, ColNeedsYou, "illegal lifecycle: in-progress status requires a stage"},
		{"two stages", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement, beadtype.StageCI}}, ColNeedsYou, "illegal lifecycle: expected at most one known stage"},
		{"queued and asked to queue", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement, QueueRequest}}, ColNeedsYou, "illegal lifecycle: a staged bead is outside planning and queueing"},
		{"dropping", beadtype.Bead{Status: "open", Labels: []string{beadtype.SetAside, beadtype.DropRequested}}, ColNeedsYou, "illegal lifecycle: set-aside requires deferred status"},
		{"dropping two stages", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI, beadtype.StageMerge, beadtype.DropRequested}}, ColNeedsYou, "illegal lifecycle: expected at most one known stage"},
		{"closed and set aside", beadtype.Bead{Status: "closed", UpdatedAt: now, Labels: []string{beadtype.SetAside}}, ColNeedsYou, "illegal lifecycle: set-aside requires deferred status"},
		{"closed and set aside long ago", beadtype.Bead{Status: "closed", UpdatedAt: now.Add(-2 * DoneFor), Labels: []string{beadtype.SetAside}}, ColNeedsYou, "illegal lifecycle: set-aside requires deferred status"},
		{"closed and held", beadtype.Bead{Status: "closed", UpdatedAt: now, Labels: []string{beadtype.StageMerge, beadtype.NeedsHuman}}, ColNeedsYou, "illegal lifecycle: closed beads carry no pending lifecycle markers"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Lifecycle(LifecycleInput{Bead: tt.b}); err == nil {
				t.Fatalf("Lifecycle accepts %+v", tt.b)
			}
			col := Column(&tt.b, State{}, false, now)
			v := Board(&tt.b, col, now)
			if col != tt.col || v.Signal != tt.signal {
				t.Errorf("column %q, signal %q; want %q, %q", col, v.Signal, tt.col, tt.signal)
			}
			if tt.col == ColNeedsYou && (v.Tone != ToneAlarm || !v.Needs) {
				t.Errorf("tone %q, needs %v; want %q, true", v.Tone, v.Needs, ToneAlarm)
			}
		})
	}
}

// A merged bead keeps its stage and refinement's check, which Lifecycle
// accepts, so it shows in Done.
func TestBoardMergedIsDone(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	b := beadtype.Bead{Status: "closed", UpdatedAt: now, Labels: []string{beadtype.StageMerge, Refined, "size:s"}}
	if _, err := Lifecycle(LifecycleInput{Bead: b}); err != nil {
		t.Fatal(err)
	}
	if col := Column(&b, State{}, false, now); col != ColDone {
		t.Errorf("column %q, want %q", col, ColDone)
	}
	b.UpdatedAt = now.Add(-2 * DoneFor)
	if col := Column(&b, State{}, false, now); col != "" {
		t.Errorf("column %q long after the merge, want none", col)
	}
}

// A failed drop of a bead in an illegal state says both.
func TestSignalDropFailedIllegal(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	b := beadtype.Bead{Status: "open", Labels: []string{beadtype.SetAside, beadtype.DropRequested}}
	col := Column(&b, State{}, true, now)
	v := Board(&b, col, now)
	v.DropFailed = true
	s, tone, needs := Signal(&b, v)
	if col != ColNeedsYou || s != "Drop failed · illegal lifecycle: set-aside requires deferred status" || tone != ToneAlarm || !needs {
		t.Errorf("column %q, signal %q %q %v", col, s, tone, needs)
	}
}

// A drop that failed is the lead's to look at, not a quiet Dropping.
func TestSignalDropFailed(t *testing.T) {
	b := beadtype.Bead{Status: "open", Labels: []string{beadtype.DropRequested}}
	v := Board(&b, ColNeedsYou, time.Now())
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
		col := Column(&all[i], State{}, false, t0)
		if col == "" {
			continue
		}
		board = append(board, Board(&all[i], col, t0))
	}
	got := BoardDeps(board, all, nil)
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

func TestBoardGoal(t *testing.T) {
	for _, tt := range []struct {
		name   string
		labels []string
		want   string
	}{
		{"rated with a goal", []string{UrgentNo, GoalPrefix + "faster-builds"}, "faster-builds"},
		{"rated with no goal", []string{UrgentNo}, ""},
		{"not rated", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := beadtype.Bead{ID: "b-1", Status: "open", Labels: tt.labels}
			if got := Board(&b, ColShaping, time.Time{}).Goal; got != tt.want {
				t.Errorf("Goal = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBoardUrgent(t *testing.T) {
	for _, tt := range []struct {
		name   string
		labels []string
		want   bool
	}{
		{"rated urgent", []string{UrgentYes}, true},
		{"rated not urgent", []string{UrgentNo}, false},
		{"not rated", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := beadtype.Bead{ID: "b-1", Status: "open", Labels: tt.labels}
			if got := Board(&b, ColShaping, time.Time{}).Urgent; got != tt.want {
				t.Errorf("Urgent = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildStage(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"a run implements it", beadtype.Bead{Status: "in_progress", Assignee: "run-1", Labels: []string{beadtype.StageImplement}}, BuildBuild},
		{"a run makes changes", beadtype.Bead{Status: "in_progress", Assignee: "run-1", Labels: []string{beadtype.StageChanges}}, BuildBuild},
		{"waits for changes", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageChanges}}, BuildBuild},
		{"in CI", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageCI}}, BuildCI},
		{"waits for review", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageReview}}, BuildReview},
		{"a run reviews it", beadtype.Bead{Status: "in_progress", Assignee: "run-2", Labels: []string{beadtype.StageReview}}, BuildReview},
		{"merging", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageMerge}}, BuildMerge},
		{"queued", beadtype.Bead{Status: "open", Labels: []string{beadtype.StageImplement}}, ""},
		{"in the backlog", beadtype.Bead{Status: "open"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			col := Column(&tt.b, State{}, false, time.Time{})
			if v := Board(&tt.b, col, time.Time{}); (col == ColBuilding) != (v.Stage != "") || v.Stage != "" && v.Stage != tt.want {
				t.Errorf("in %s, Stage = %q, want %q only when building", col, v.Stage, tt.want)
			}
		})
	}
}

func TestBoardBuildTracker(t *testing.T) {
	const pr = "https://example.com/pull/1"
	changes := Review{PR: pr, Verdict: contract.VerdictChanges, Changes: 1, Items: make([]contract.Item, 2)}
	approved := Review{PR: pr, Verdict: contract.VerdictMerge, Changes: 1, Since: time.Unix(1, 0)}
	for _, tt := range []struct {
		name, current, reason string
		review                Review
		stage, rework, signal string
		rounds, items         int
	}{
		{"first build", beadtype.StageImplement, "", Review{}, BuildBuild, "", "Implementing", 0, 0},
		{"first CI", beadtype.StageCI, "", Review{}, BuildCI, "", "In CI", 0, 0},
		{"first CI failure", beadtype.StageChanges, ChangesCI, Review{}, BuildCI, "Fixing CI", "Fixing CI", 0, 0},
		{"updating branch before first review", beadtype.StageChanges, ChangesUpdate, Review{}, BuildCI, "Updating branch", "Updating branch", 0, 0},
		{"first review", beadtype.StageReview, "", Review{}, BuildReview, "", "In review", 0, 0},
		{"review changes without history", beadtype.StageChanges, ChangesReview, Review{}, BuildBuild, "Fixing", "Fixing", 0, 0},
		{"review fixes", beadtype.StageChanges, ChangesReview, changes, BuildBuild, "Fixing 2 items", "Fixing 2 items", 1, 2},
		{"review fixes with no items", beadtype.StageChanges, ChangesReview, Review{PR: pr, Verdict: contract.VerdictChanges, Changes: 2}, BuildBuild, "Fixing", "Fixing", 2, 0},
		{"review fix with one item", beadtype.StageChanges, ChangesReview, Review{PR: pr, Verdict: contract.VerdictChanges, Changes: 1, Items: []contract.Item{{N: 1}}}, BuildBuild, "Fixing 1 item", "Fixing 1 item", 1, 1},
		{"fixes in CI", beadtype.StageCI, "", changes, BuildCI, "", "In CI", 1, 2},
		{"CI failure after review", beadtype.StageChanges, ChangesCI, changes, BuildCI, "Fixing CI", "Fixing CI", 1, 2},
		{"next review", beadtype.StageReview, "", changes, BuildReview, "", "In review", 1, 2},
		{"updating approved branch", beadtype.StageChanges, ChangesUpdate, approved, BuildMerge, "Updating branch", "Updating branch", 1, 0},
		{"CI after branch update", beadtype.StageCI, "", approved, BuildCI, "", "In CI", 1, 0},
		{"re-review after branch update", beadtype.StageReview, "", approved, BuildReview, "", "In review", 1, 0},
		{"merging after changes", beadtype.StageMerge, "", approved, BuildMerge, "", "Merging", 1, 0},
		{"merging first pass", beadtype.StageMerge, "", Review{PR: pr, Verdict: contract.VerdictMerge}, BuildMerge, "", "Merging", 0, 0},
		{"new PR after review", beadtype.StageCI, "", Review{PR: "https://example.com/pull/0", Verdict: contract.VerdictChanges, Changes: 2, Items: changes.Items}, BuildCI, "", "In CI", 0, 0},
		{"new PR after approval", beadtype.StageReview, "", Review{PR: "https://example.com/pull/0", Verdict: contract.VerdictMerge, Since: approved.Since}, BuildReview, "", "In review", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := beadtype.Bead{Status: beadtype.StatusInProgress, Labels: []string{tt.current}, Assignee: "run-1"}
			s := State{PR: pr, Review: tt.review, Changes: tt.reason}
			v := boardWith(&b, ColBuilding, s, true, time.Time{})
			if v.Stage != tt.stage || v.Rework != tt.rework || v.Rounds != tt.rounds || v.Items != tt.items {
				t.Errorf("tracker = (%q, %q, %d, %d), want (%q, %q, %d, %d)",
					v.Stage, v.Rework, v.Rounds, v.Items, tt.stage, tt.rework, tt.rounds, tt.items)
			}
			if v.Signal != tt.signal || v.Tone != ToneQuiet || v.Needs {
				t.Errorf("signal = (%q, %q, %v), want (%q, %q, false)", v.Signal, v.Tone, v.Needs, tt.signal, ToneQuiet)
			}
			if want := tt.current == beadtype.StageMerge; v.AtMerge != want {
				t.Errorf("at merge = %v, want %v", v.AtMerge, want)
			}
		})
	}
	t.Run("unreadable state", func(t *testing.T) {
		b := beadtype.Bead{Labels: []string{beadtype.StageChanges}}
		v := boardWith(&b, ColBuilding, State{PR: pr, Review: changes, Changes: ChangesReview}, false, time.Time{})
		if v.Stage != BuildBuild || v.Rework != "" || v.Rounds != 0 || v.Items != 0 {
			t.Errorf("tracker = (%q, %q, %d, %d), want Build alone", v.Stage, v.Rework, v.Rounds, v.Items)
		}
	})
}

// A bead waiting on the lead carries what an act on it sends: its seen stamp
// and its question; a queued one carries neither.
func TestBoardNeedsYou(t *testing.T) {
	q := contract.Question{ID: "3", Proposal: "I'll retry.", Ask: "Retry?", Pick: "A", Why: "It is safe.",
		Options: []contract.Option{{Choice: "Retry", Consequence: "it runs again"}, {Choice: "Drop it", Consequence: "it closes", Then: contract.ThenClose}}}
	raw, err := json.Marshal(State{V: StateVersion, Question: &q})
	if err != nil {
		t.Fatal(err)
	}
	meta := map[string]json.RawMessage{beadtype.MetaKey: raw}
	waiting := beadtype.Bead{ID: "b-1", Status: "blocked", Labels: []string{beadtype.StageCI, beadtype.NeedsHuman}, Metadata: meta}
	v := Board(&waiting, Column(&waiting, State{}, false, time.Time{}), time.Time{})
	if v.Column != ColNeedsYou || v.Seen != Hash(&waiting) {
		t.Errorf("waiting bead: column %q, seen %q; want %q, %q", v.Column, v.Seen, ColNeedsYou, Hash(&waiting))
	}
	want := BoardQuestion{ID: "3", Ask: "Retry?", Proposal: "I'll retry.", Why: "It is safe.", Pick: "A", Options: []BoardOption{
		{Letter: "A", Choice: "Retry", Consequence: "it runs again"}, {Letter: "B", Choice: "Drop it", Consequence: "it closes", Then: contract.ThenClose}}}
	if v.Question == nil || v.Question.ID != want.ID || v.Question.Ask != want.Ask || v.Question.Pick != want.Pick || !slices.Equal(v.Question.Options, want.Options) {
		t.Errorf("question = %+v, want %+v", v.Question, want)
	}
	queued := beadtype.Bead{ID: "b-2", Status: "open", Labels: []string{beadtype.StageImplement}, Metadata: meta}
	if v := Board(&queued, ColQueued, time.Time{}); v.Seen != "" || v.Question != nil {
		t.Errorf("queued bead: seen %q, question %+v; want neither", v.Seen, v.Question)
	}
}

func TestBoardPlaces(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 1, h, 0, 0, 0, time.UTC) }
	queued := func(id string, prio, h int) beadtype.Bead {
		return beadtype.Bead{ID: id, Status: "open", Priority: prio, CreatedAt: at(h), Labels: []string{beadtype.StageImplement}}
	}
	building := beadtype.Bead{ID: "building", Status: "in_progress", Assignee: "run-1", CreatedAt: at(0), Labels: []string{beadtype.StageImplement}}
	cases := []struct {
		name    string
		all     []beadtype.Bead
		waitsOn map[string][]Ref
		want    map[string]int
	}{
		{
			name: "start order",
			all:  []beadtype.Bead{queued("q-late-p0", 0, 3), queued("q-early-p4", 4, 1), queued("q-tie-b", 2, 2), queued("q-tie-a", 2, 2), building},
			want: map[string]int{"q-early-p4": 1, "q-tie-a": 2, "q-tie-b": 3, "q-late-p0": 4, "building": 0},
		},
		{
			name:    "waits on an open bead",
			all:     []beadtype.Bead{queued("blocked-first", 2, 1), queued("free-b", 2, 2), queued("free-c", 2, 3), building},
			waitsOn: map[string][]Ref{"blocked-first": {{ID: "building"}}},
			want:    map[string]int{"blocked-first": 0, "free-b": 1, "free-c": 2, "building": 0},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var board []BoardBead
			for i := range c.all {
				v := Board(&c.all[i], Column(&c.all[i], State{}, false, time.Time{}), time.Time{})
				v.WaitsOn = c.waitsOn[v.ID]
				board = append(board, v)
			}
			got := map[string]int{}
			for _, v := range BoardPlaces(board, c.all) {
				got[v.ID] = v.Place
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("places = %v, want %v", got, c.want)
			}
		})
	}
}

func TestBoardPR(t *testing.T) {
	const pr = "https://github.com/acme/factory/pull/352"
	b := beadtype.Bead{Labels: []string{beadtype.StageCI}}
	for _, tt := range []struct {
		name, column, pr string
		readable, want   bool
	}{
		{"building with PR", ColBuilding, pr, true, true},
		{"building without PR", ColBuilding, "", true, false},
		{"unreadable state", ColBuilding, pr, false, false},
		{"outside building", ColDone, pr, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(boardWith(&b, tt.column, State{PR: tt.pr}, tt.readable, time.Time{}))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			got, ok := fields["pr"]
			if ok != tt.want || ok && string(got) != `"`+tt.pr+`"` {
				t.Errorf("pr field = %s (present: %t), want URL %q (present: %t)", got, ok, tt.pr, tt.want)
			}
		})
	}
}

func TestBoardSources(t *testing.T) {
	now := time.Now()
	const originPR = "https://github.com/acme/project/pull/349"
	origin := beadtype.Bead{
		ID: "b-origin", Title: "Original work", Status: beadtype.StatusClosed,
		Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":1,"pr":"` + originPR + `"}`)},
	}
	all := []beadtype.Bead{origin}
	var cards []BoardBead
	for _, entry := range beadtype.Sources {
		b := beadtype.Bead{ID: entry.Name, Labels: []string{beadtype.SourcePrefix + entry.Name}}
		if entry.Name == beadtype.FollowUp {
			b.Description = "Follow-up from the review of PR #349: address the finding."
			b.Dependencies = []beadtype.Dep{{Type: "discovered-from", DependsOn: origin.ID}}
		}
		all = append(all, b)
		cards = append(cards, Board(&b, ColShaping, now))
	}
	cards = append(cards, Board(&beadtype.Bead{ID: "unknown"}, ColShaping, now))
	got := BoardDeps(cards, all, nil)
	for i, entry := range beadtype.Sources {
		t.Run(entry.Name, func(t *testing.T) {
			card := got[i]
			if card.Source != entry.Tag || card.SourceMeans != entry.Means {
				t.Errorf("source = (%q, %q), want (%q, %q)", card.Source, card.SourceMeans, entry.Tag, entry.Means)
			}
			if entry.Name == beadtype.FollowUp {
				if want := (Ref{ID: origin.ID, Title: origin.Title}); card.From == nil || *card.From != want || card.FromPR != originPR || card.FromPRSource != prFromOrigin || card.FromPRNumber != "#349" {
					t.Errorf("origin = (%+v, %q), want (%+v, %q)", card.From, card.FromPR, want, originPR)
				}
			} else if card.From != nil || card.FromPR != "" {
				t.Errorf("unexpected origin = (%+v, %q)", card.From, card.FromPR)
			}
		})
	}
	if card := got[len(got)-1]; card.Source != "" || card.SourceMeans != "" || card.From != nil || card.FromPR != "" {
		t.Errorf("unknown source = (%q, %q, %+v, %q)", card.Source, card.SourceMeans, card.From, card.FromPR)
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
			d := Detail(&b, ColShaping, State{PR: "https://github.com/acme/project/pull/19"}, time.Now(), func(string) string { return "" })
			if d.Source != "follow-up" || d.From == nil || d.From.ID != "b-origin" || d.FromPR != tc.want {
				t.Errorf("source = (%q, %+v, %q), want follow-up from b-origin with PR %q", d.Source, d.From, d.FromPR, tc.want)
			}
		})
	}
}

func TestFlakyFollowUpOriginPR(t *testing.T) {
	const recorded = "https://github.com/acme/project/pull/17"
	for _, tc := range []struct{ name, current string }{
		{"no current PR", ""},
		{"replacement PR", "https://github.com/acme/project/pull/19"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			origin := beadtype.Bead{
				ID: "b-origin", Title: "Original work",
				Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(fmt.Sprintf(`{"v":1,"pr":%q}`, tc.current))},
			}
			b := beadtype.Bead{
				ID:           "b-found",
				Description:  fmt.Sprintf("CI check %q failed on %s at abcdef0, and the author judged it flaky and unrelated to the change:", `test "macOS"`, recorded),
				Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: origin.ID}},
			}
			card := BoardDeps([]BoardBead{Board(&b, ColShaping, now)}, []beadtype.Bead{b, origin}, nil)[0]
			detail := Detail(&b, ColShaping, State{}, now, func(string) string { return "" })
			detail.SetOrigin(&origin)
			if card.FromPR != recorded || detail.FromPR != recorded ||
				card.FromPRSource != prFromDescription || detail.FromPRSource != prFromDescription {
				t.Errorf("origin PR: board = %q, detail = %q, want %q", card.FromPR, detail.FromPR, recorded)
			}
		})
	}
}

func TestBoardOriginPRResolution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		origin     []beadtype.Bead
		originRead bool
		brief      bool
	}{
		{name: "missing origin"},
		{name: "read empty description and origin has no PR", origin: []beadtype.Bead{{ID: "origin"}}, originRead: true},
		{name: "unread description and origin has no PR", origin: []beadtype.Bead{{ID: "origin"}}, originRead: true, brief: true},
		{
			name:   "unreadable origin metadata",
			origin: []beadtype.Bead{{ID: "origin", Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":99}`)}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &beadtype.Bead{ID: "follow-up", Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin"}}}
			build := Board
			if tc.brief {
				build = BoardFromBrief
			}
			got := BoardDeps([]BoardBead{build(b, ColDone, time.Time{})}, tc.origin, nil)[0]
			if got.FromPR != "" || got.FromOriginRead != tc.originRead || got.FromDescriptionUnread != tc.brief {
				t.Errorf("origin PR = %q, origin read = %v, description unread = %v; want empty PR, origin read = %v, description unread = %v",
					got.FromPR, got.FromOriginRead, got.FromDescriptionUnread, tc.originRead, tc.brief)
			}
		})
	}
}

func TestBoardOriginPRNumberSurvivesURLRemoval(t *testing.T) {
	b := &beadtype.Bead{
		ID: "follow-up", Description: "Follow-up from the review of PR #349.",
		Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin"}},
	}
	card := Board(b, ColDone, time.Time{})
	const url = "https://github.com/acme/project/pull/349"
	card.SetOrigin(&beadtype.Bead{
		ID:       "origin",
		Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":1,"pr":"` + url + `"}`)},
	})
	if card.FromPRNumber != "#349" || card.FromPR != url {
		t.Fatalf("linked provenance = (%q, %q), want #349 and %s", card.FromPRNumber, card.FromPR, url)
	}
	card.SetOrigin(&beadtype.Bead{ID: "origin"})
	if card.FromPR != "#349" || card.FromPRSource != prFromDescription {
		t.Errorf("provenance after removal = (%q, %q), want #349 from description", card.FromPR, card.FromPRSource)
	}
}

func TestBoardDepsPrefersLaterOriginRead(t *testing.T) {
	const url = "https://github.com/acme/project/pull/349"
	withPR := beadtype.Bead{
		ID:       "origin",
		Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":1,"pr":"` + url + `"}`)},
	}
	withoutPR := beadtype.Bead{ID: "origin"}
	b := &beadtype.Bead{
		ID: "follow-up", Description: "Follow-up from the review of PR #349.",
		Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin"}},
	}
	for _, tc := range []struct {
		name   string
		listed beadtype.Bead
		later  []beadtype.Bead
		want   string
	}{
		{"matching URL added", withoutPR, []beadtype.Bead{withPR}, url},
		{"matching URL removed", withPR, []beadtype.Bead{withoutPR}, "#349"},
		{"no later result", withPR, nil, url},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card := Board(b, ColDone, time.Time{})
			got := BoardDeps([]BoardBead{card}, []beadtype.Bead{tc.listed}, tc.later)[0]
			if got.FromPR != tc.want || got.FromPRNumber != "#349" || !got.FromOriginRead {
				t.Errorf("origin PR = %q, number = %q, read = %v; want %q, #349, true",
					got.FromPR, got.FromPRNumber, got.FromOriginRead, tc.want)
			}
		})
	}
}
