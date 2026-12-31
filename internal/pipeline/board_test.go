package pipeline

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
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
	v := Board(&ready, ColShaping, false, now)
	if !v.MeetsBar || v.Seen != Hash(&ready) || v.Size != "s" || len(v.Risks) != 1 || v.NotWhy != "" {
		t.Errorf("ready bead: %+v", v)
	}
	if !v.CanQueue || !v.ShapeFirst || !v.CanLater {
		t.Errorf("a bead being shaped: queue %v, shape first %v, not now %v; want Queue it to shape it first, and not now", v.CanQueue, v.ShapeFirst, v.CanLater)
	}
	shaped := ready
	shaped.Labels = []string{beadtype.Ready, "size:s", Refined}
	if v := Board(&shaped, ColLater, false, now); !v.CanQueue || !v.CanLater {
		t.Errorf("a shaped bead waiting for room: queue %v, not now %v; want both", v.CanQueue, v.CanLater)
	}
	risky := ready
	risky.Labels = append(slices.Clone(shaped.Labels), "risk:security")
	if v := Board(&risky, ColNeedsYou, false, now); v.CanQueue || len(v.ToApprove) != 1 || !v.CanLater {
		t.Errorf("a shaped bead with a risk: %+v; want approve, not queue", v)
	}
	// Not now on it: in Later, Queue it allows the risk; no Approve first.
	later := risky
	later.Status, later.Labels = "deferred", append(slices.Clone(risky.Labels), beadtype.SetAside)
	if v := Board(&later, ColLater, false, now); !v.CanQueue || v.CanLater {
		t.Errorf("a risky bead set aside: queue %v, not now %v; want only queue", v.CanQueue, v.CanLater)
	}
	edited := ready
	edited.Design = "x.go"
	if v := Board(&edited, ColShaping, false, now); v.MeetsBar || !v.ShapeFirst || !strings.Contains(v.NotWhy, "out of scope") {
		t.Errorf("a ready bead edited below the bar: %+v", v)
	}
	filed := beadtype.Bead{ID: "b-2", Status: "open"}
	if v := Board(&filed, ColShaping, false, now); v.MeetsBar || v.NotWhy != "" {
		t.Errorf("a bead filed for more planning: %+v", v)
	}
	staged := ready
	staged.Labels = append(slices.Clone(ready.Labels), beadtype.StageImplement)
	if v := Board(&staged, ColQueued, false, now); v.MeetsBar {
		t.Errorf("a queued bead meets the bar: %+v", v)
	}
	stale := beadtype.Bead{ID: "b-3", Title: "Old follow-up", Status: "deferred", Description: "details", UpdatedAt: now.Add(-StaleLaterFor)}
	if v := Board(&stale, ColLater, false, now); !v.StaleLater || v.Seen != Hash(&stale) || v.Owner != OwnerLater || v.Needs {
		t.Errorf("stale bead in Later: %+v", v)
	}
	fresh := stale
	fresh.UpdatedAt = now.Add(-StaleLaterFor + time.Second)
	if v := Board(&fresh, ColLater, false, now); v.StaleLater || v.Seen != Hash(&fresh) || !v.CanQueue {
		t.Errorf("fresh bead in Later: %+v; want Queue it, not stale", v)
	}
	unreadable := stale
	unreadable.Metadata = map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":99}`)}
	if v := Board(&unreadable, ColLater, false, now); v.StaleLater || v.Seen != "" {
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
			d := Detail(&b, Column(&b, tt.state, false, now), tt.state, false, now, nil)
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
			entry := Board(&b, col, false, now)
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
			v := Board(&c.b, c.col, false, now)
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
			v := Board(&tt.b, Column(&tt.b, s, false, now), false, now)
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
			v := Board(&tt.b, col, false, now)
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

// Pending and failed drops compute DropFailed, Signal, Tone and Needs inside
// the shared card builder for full cards, brief cards and details.
func TestBoardDropFailed(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name       string
		b          beadtype.Bead
		dropFailed bool
		wantCol    string
		signal     string
		tone       string
		needs      bool
	}{
		{
			name:    "pending drop",
			b:       beadtype.Bead{ID: "b-1", Status: beadtype.StatusOpen, Labels: []string{beadtype.DropRequested}},
			wantCol: ColShaping,
			signal:  "Dropping",
			tone:    ToneQuiet,
		},
		{
			name:       "failed drop",
			b:          beadtype.Bead{ID: "b-1", Status: beadtype.StatusOpen, Labels: []string{beadtype.DropRequested}},
			dropFailed: true,
			wantCol:    ColNeedsYou,
			signal:     "Drop failed",
			tone:       ToneAlarm,
			needs:      true,
		},
		{
			name:       "failed drop with illegal state",
			b:          beadtype.Bead{ID: "b-1", Status: beadtype.StatusOpen, Labels: []string{beadtype.SetAside, beadtype.DropRequested}},
			dropFailed: true,
			wantCol:    ColNeedsYou,
			signal:     "Drop failed · illegal lifecycle: set-aside requires deferred status",
			tone:       ToneAlarm,
			needs:      true,
		},
		{
			name:    "ordinary card",
			b:       beadtype.Bead{ID: "b-1", Status: beadtype.StatusOpen, Labels: []string{beadtype.StageCI}},
			wantCol: ColBuilding,
			signal:  "In CI",
			tone:    ToneQuiet,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			col := Column(&tt.b, State{}, tt.dropFailed, now)
			if col != tt.wantCol {
				t.Fatalf("Column = %q, want %q", col, tt.wantCol)
			}
			for _, builder := range []struct {
				name string
				card BoardBead
			}{
				{"Board", Board(&tt.b, col, tt.dropFailed, now)},
				{"BoardFromBrief", BoardFromBrief(&tt.b, col, tt.dropFailed, now)},
				{"Detail", Detail(&tt.b, col, State{}, tt.dropFailed, now, func(string) string { return "" }).BoardBead},
			} {
				t.Run(builder.name, func(t *testing.T) {
					v := builder.card
					if v.DropFailed != tt.dropFailed || v.Signal != tt.signal || v.Tone != tt.tone || v.Needs != tt.needs {
						t.Errorf("got DropFailed=%v Signal=%q Tone=%q Needs=%v; want DropFailed=%v Signal=%q Tone=%q Needs=%v",
							v.DropFailed, v.Signal, v.Tone, v.Needs, tt.dropFailed, tt.signal, tt.tone, tt.needs)
					}
				})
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
			if got := Board(&b, ColShaping, false, time.Time{}).Goal; got != tt.want {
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
			if got := Board(&b, ColShaping, false, time.Time{}).Urgent; got != tt.want {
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
			if v := Board(&tt.b, col, false, time.Time{}); (col == ColBuilding) != (v.Stage != "") || v.Stage != "" && v.Stage != tt.want {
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
			v := boardWith(&b, ColBuilding, s, true, false, time.Time{})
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
		v := boardWith(&b, ColBuilding, State{PR: pr, Review: changes, Changes: ChangesReview}, false, false, time.Time{})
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
	v := Board(&waiting, Column(&waiting, State{}, false, time.Time{}), false, time.Time{})
	if v.Column != ColNeedsYou || v.Seen != Hash(&waiting) {
		t.Errorf("waiting bead: column %q, seen %q; want %q, %q", v.Column, v.Seen, ColNeedsYou, Hash(&waiting))
	}
	want := BoardQuestion{ID: "3", Ask: "Retry?", Proposal: "I'll retry.", Why: "It is safe.", Pick: "A", Options: []BoardOption{
		{Letter: "A", Choice: "Retry", Consequence: "it runs again"}, {Letter: "B", Choice: "Drop it", Consequence: "it closes", Then: contract.ThenClose}}}
	if v.Question == nil || v.Question.ID != want.ID || v.Question.Ask != want.Ask || v.Question.Pick != want.Pick || !slices.Equal(v.Question.Options, want.Options) {
		t.Errorf("question = %+v, want %+v", v.Question, want)
	}
	queued := beadtype.Bead{ID: "b-2", Status: "open", Labels: []string{beadtype.StageImplement}, Metadata: meta}
	if v := Board(&queued, ColQueued, false, time.Time{}); v.Seen != "" || v.Question != nil {
		t.Errorf("queued bead: seen %q, question %+v; want neither", v.Seen, v.Question)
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
			data, err := json.Marshal(boardWith(&b, tt.column, State{PR: tt.pr}, tt.readable, false, time.Time{}))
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
