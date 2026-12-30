package pipeline

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

// ev is a record event at minute m.
func ev(m int, d runrec.Doc) Event {
	if d.Skill == "" {
		d.Skill = runrec.SkillDispatch
	}
	return Event{At: t0.Add(time.Duration(m) * time.Minute), Record: &d}
}

func answer(text string) Event { return Event{Answer: text} }

func fold(es ...Event) State {
	var s State
	for _, e := range es {
		s = Step(s, e)
	}
	return s
}

func TestStepFailures(t *testing.T) {
	crash := ev(1, runrec.Doc{Mode: runrec.ModeCrash, Model: "claude:a"})
	timeout := ev(2, runrec.Doc{Mode: runrec.ModeTimeout, Model: "agy:b"})
	limit := ev(3, runrec.Doc{Mode: runrec.ModeInterrupted})
	ci := ev(4, runrec.Doc{Mode: runrec.ModeCI})
	cases := []struct {
		name  string
		s     State
		want  int
		model string
	}{
		{name: "crash and timeout count", s: fold(crash, timeout), want: 2, model: "agy:b"},
		{name: "an interruption keeps the last failure", s: fold(crash, limit), want: 1, model: "claude:a"},
		{name: "any other record is progress", s: fold(crash, ci)},
		{name: "the lead's answer starts over", s: fold(crash, timeout, answer("Retry."))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.s.Failures != c.want || c.s.FailedModel != c.model {
				t.Errorf("failure count and model = %d, %q, want %d, %q", c.s.Failures, c.s.FailedModel, c.want, c.model)
			}
		})
	}
}

func TestStepInfra(t *testing.T) {
	infra := ev(1, runrec.Doc{Mode: runrec.ModeInterrupted, Infra: true})
	limit := ev(2, runrec.Doc{Mode: runrec.ModeInterrupted})
	crash := ev(3, runrec.Doc{Mode: runrec.ModeCrash})
	found := ev(4, runrec.Doc{Mode: runrec.ModeFound, Found: []runrec.Bead{{Title: "x"}}})
	cases := []struct {
		name string
		s    State
		want int
	}{
		{"runtime failures in a row count", fold(infra, infra, infra), 3},
		{"another interruption starts over", fold(infra, infra, limit, infra), 1},
		{"a failure starts over", fold(infra, crash), 0},
		{"bookkeeping leaves it", fold(infra, found, infra), 2},
		{"the lead's answer starts over", fold(infra, infra, answer("Try again.")), 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.s.Infra != c.want {
				t.Errorf("%d, want %d", c.s.Infra, c.want)
			}
		})
	}
}

// Beads found to file stay in the state, once per title and whatever the
// bead does meanwhile, until a record says they were filed. Recording them
// leaves the bead's own facts as they are.
func TestStepFound(t *testing.T) {
	bead := func(title string) runrec.Bead { return runrec.Bead{Title: title, Type: "bug", Priority: 2} }
	found := func(m int, head string, bs ...runrec.Bead) Event {
		return ev(m, runrec.Doc{Mode: runrec.ModeFound, Head: head, Found: bs})
	}
	filed := func(m int, bs ...runrec.Bead) Event { return ev(m, runrec.Doc{Mode: runrec.ModeFiled, Found: bs}) }
	flaky := ev(1, runrec.Doc{Mode: runrec.ModeRerun, Head: "h1", Rerun: &runrec.Rerun{Kind: RerunFlaky, Checks: []string{"a"}}})
	stopped := ev(1, runrec.Doc{Mode: runrec.ModeInterrupted, Model: "m", Session: "s"})
	crash := ev(1, runrec.Doc{Mode: runrec.ModeCrash})
	review := ev(3, runrec.Doc{Skill: runrec.SkillReview, PR: "p", Review: &contract.ReviewRecord{Verdict: "changes"}})
	titles := func(s State) []string {
		var out []string
		for _, b := range s.Found {
			out = append(out, b.Title)
		}
		return out
	}
	cases := []struct {
		name      string
		s         State
		found     []string
		confirmed bool
	}{
		{"found at the flaky rerun's head", fold(flaky, found(2, "h1", bead("a"))), []string{"a"}, true},
		{"found at another head confirms nothing", fold(flaky, found(2, "h2", bead("a"))), []string{"a"}, false},
		{"once per title", fold(found(1, "h1", bead("a")), found(2, "h1", bead("a"), bead("b"))), []string{"a", "b"}, false},
		{"kept through other records", fold(found(1, "h1", bead("a")), review, answer("OK")), []string{"a"}, false},
		{"filed ones leave", fold(found(1, "h1", bead("a"), bead("b")), filed(2, bead("a"))), []string{"b"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := titles(c.s); !slices.Equal(got, c.found) {
				t.Errorf("found %v, want %v", got, c.found)
			}
			if c.s.Reruns.Confirmed != c.confirmed {
				t.Errorf("confirmed %v, want %v", c.s.Reruns.Confirmed, c.confirmed)
			}
		})
	}
	ci := ev(1, runrec.Doc{Mode: runrec.ModeCI})
	s := fold(ci, crash, stopped, found(2, "h1", bead("a")), filed(3, bead("a")))
	if s.Stopped == nil || s.Failures != 1 || s.Changes != ChangesCI {
		t.Errorf("recording what to file changed the bead's facts: %+v", s)
	}
}

func TestStepChangesAndAnswer(t *testing.T) {
	review := ev(1, runrec.Doc{Skill: runrec.SkillReview, PR: "p", Review: &contract.ReviewRecord{Verdict: "changes"}})
	cases := []struct {
		name          string
		s             State
		changes, answ string
	}{
		{"review", fold(review, ev(2, runrec.Doc{Mode: runrec.ModeCrash})), ChangesReview, ""},
		{"ci, then reruns", fold(review, ev(2, runrec.Doc{Mode: runrec.ModeCI}), ev(3, runrec.Doc{Mode: runrec.ModeRerun, Head: "h", Rerun: &runrec.Rerun{Kind: RerunInfra}})), ChangesCI, ""},
		{"update", fold(ev(1, runrec.Doc{Mode: runrec.ModeUpdate})), ChangesUpdate, ""},
		{"an implement run clears it", fold(review, ev(2, runrec.Doc{Skill: runrec.SkillImplement, Outcome: beadtype.StageCI})), "", ""},
		{"an escalating implement run leaves it for the run after the answer",
			fold(review, ev(2, runrec.Doc{Skill: runrec.SkillImplement, Outcome: beadtype.NeedsHuman}), answer("A.")), ChangesReview, "A."},
		{"a model label escalation leaves it for the run after the answer",
			fold(review, ev(2, runrec.Doc{Mode: runrec.ModeModel, Outcome: beadtype.NeedsHuman}), answer("A.")), ChangesReview, "A."},
		{"a hand-up leaves it for the advanced run",
			fold(review, ev(2, runrec.Doc{Skill: runrec.SkillImplement, Outcome: beadtype.StageChanges, Implement: &contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAdvanced, Advanced: "races"}}})), ChangesReview, ""},
		{"a hand-up keeps the lead's answer for the advanced run",
			fold(review, answer("A."), ev(2, runrec.Doc{Skill: runrec.SkillImplement, Outcome: beadtype.StageChanges, Implement: &contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAdvanced, Advanced: "races"}}})), ChangesReview, "A."},
		{"a plan run leaves it", fold(review, ev(2, runrec.Doc{Skill: runrec.SkillPlan})), ChangesReview, ""},
		{"answers since the last skill run", fold(answer("old"), review, answer("A."), ev(2, runrec.Doc{Mode: runrec.ModeMerge}), answer(" B. ")), "", "A.\n\nB."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.s.Changes != c.changes || c.s.Answer != c.answ {
				t.Errorf("changes %q answer %q", c.s.Changes, c.s.Answer)
			}
		})
	}
}

func TestStepAuthor(t *testing.T) {
	flaky := &contract.Flaky{Checks: []string{"test"}, Evidence: "races"}
	s := fold(ev(1, runrec.Doc{Skill: runrec.SkillImplement, Model: "claude:claude-opus-5-5", Session: "s-1", Head: "h1", PR: "p",
		Implement: &contract.Implement{Outcome: contract.Outcome{Kind: "flaky", Flaky: flaky}}}))
	if s.Author.Model != "claude:claude-opus-5-5" || s.Author.Session != "s-1" || s.PR != "p" || s.FlakyAt("h1") != flaky || s.FlakyAt("h2") != nil {
		t.Fatalf("%+v", s.Author)
	}
	s = Step(s, ev(2, runrec.Doc{Skill: runrec.SkillImplement, Model: "claude:claude-opus-5-5", Head: "h2", Implement: &contract.Implement{Outcome: contract.Outcome{Kind: "done"}}}))
	if s.Author.Session != "" || s.FlakyAt("h2") != nil || s.PR != "p" {
		t.Fatalf("%+v", s.Author)
	}
}

// AuthorModels are every implement run's model, once each; a state stored
// before Authors was kept still names its latest author.
func TestAuthorModels(t *testing.T) {
	impl := func(m int, model string) Event { return ev(m, runrec.Doc{Skill: runrec.SkillImplement, Model: model}) }
	for _, c := range []struct {
		name string
		s    State
		want []string
	}{
		{"none", fold(), nil},
		{"one run", fold(impl(1, "claude:a")), []string{"claude:a"}},
		{"failover and back", fold(impl(1, "claude:a"), impl(2, "agy:b"), impl(3, "claude:a")), []string{"claude:a", "agy:b"}},
		{"no model recorded", fold(impl(1, "none"), ev(2, runrec.Doc{Mode: runrec.ModeCrash, Model: "claude:c"})), nil},
		{"stored before Authors", State{Author: &Author{Model: "claude:a"}}, []string{"claude:a"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.s.AuthorModels(); !slices.Equal(got, c.want) {
				t.Errorf("AuthorModels = %q, want %q", got, c.want)
			}
		})
	}
}

func TestStepReview(t *testing.T) {
	rev := func(m int, pr, head, verdict string, items ...int) Event {
		rr := &contract.ReviewRecord{Verdict: verdict}
		for _, n := range items {
			rr.Items = append(rr.Items, contract.Item{N: n})
		}
		return ev(m, runrec.Doc{Skill: runrec.SkillReview, PR: pr, Head: head, Review: rr})
	}
	merge := rev(3, "p1", "h2", "merge")
	s := fold(rev(1, "p1", "h1", "changes", 1, 4), merge, rev(5, "p1", "h3", "changes", 4), rev(6, "p1", "h3", "none"), rev(7, "", "h3", "changes"))
	r := s.ReviewOf("p1")
	if r.Changes != 2 || r.Head != "h3" || r.Verdict != "changes" || r.LastItem != 4 || len(r.Items) != 1 || !r.Since.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("%+v", r)
	}
	if a := ReviewApproval(s, "p1"); a.Reviewed != "" || !a.Since.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("sent back after approval: %+v", a)
	}
	s = Step(s, rev(8, "p1", "h4", "merge"))
	if a := ReviewApproval(s, "p1"); a.Reviewed != "h4" || !a.Since.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("approved again keeps its place: %+v", a)
	}
	s = Step(s, rev(9, "p2", "h9", "changes"))
	if r := s.ReviewOf("p2"); r.Changes != 1 || !r.Since.IsZero() {
		t.Errorf("a new PR starts over: %+v", r)
	}
	if r := s.ReviewOf("p1"); r.Changes != 0 || r.Head != "" {
		t.Errorf("another PR reads empty: %+v", r)
	}
}

func TestStepReruns(t *testing.T) {
	rerun := func(m int, head, kind string) Event {
		return ev(m, runrec.Doc{Mode: runrec.ModeRerun, Head: head, Rerun: &runrec.Rerun{Kind: kind, Checks: []string{"test"}}})
	}
	s := fold(rerun(1, "h1", RerunInfra), rerun(2, "h1", RerunInfra))
	if s.RerunsAt("h1").Infra != 2 || s.RerunsAt("h2").Infra != 0 {
		t.Fatalf("%+v", s.Reruns)
	}
	if s = Step(s, answer("Fixed the runners.")); s.RerunsAt("h1").Infra != 0 {
		t.Errorf("the answer reruns: %+v", s.Reruns)
	}
	s = fold(rerun(1, "h1", RerunInfra), rerun(2, "h1", RerunFlaky), answer("x"))
	if f := s.RerunsAt("h1").Flaky; f == nil || f.Checks[0] != "test" {
		t.Errorf("the flaky rerun outlives the answer: %+v", s.Reruns)
	}
	if s = Step(s, rerun(3, "h2", RerunInfra)); s.RerunsAt("h2").Flaky != nil || s.RerunsAt("h2").Infra != 1 {
		t.Errorf("a new head starts over: %+v", s.Reruns)
	}
}

func TestStepNoPRAndQuestion(t *testing.T) {
	q := &contract.Question{Ask: "Which?"}
	sentBack := ev(1, runrec.Doc{Mode: runrec.ModeNoPR, Outcome: "stage:implement"})
	asked := ev(2, runrec.Doc{Mode: runrec.ModeNoPR, Outcome: "needs-human", Question: q})
	s := fold(sentBack, asked)
	if !s.NoPR || s.Question != q || !s.Updated.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("%+v", s)
	}
	if s = Step(s, answer("Try again.")); s.NoPR || s.Question != q {
		t.Errorf("after the answer: %+v", s)
	}
	if fold(asked).NoPR {
		t.Error("the escalation itself is no send-back")
	}
}

func TestNextQuestionID(t *testing.T) {
	cases := []struct {
		name string
		q    *contract.Question
		want string
	}{
		{"first question", nil, "1"},
		{"after question 1", &contract.Question{ID: "1"}, "2"},
		{"after question 9", &contract.Question{ID: "9"}, "10"},
		{"after a question stored without an id", &contract.Question{Ask: "Which?"}, "1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := (State{Question: c.q}).NextQuestionID(); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestLoadState(t *testing.T) {
	b := func(raw string) *beadtype.Bead {
		bd := &beadtype.Bead{ID: "b"}
		if raw != "" {
			bd.Metadata = map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(raw)}
		}
		return bd
	}
	if _, ok, err := LoadState(b("")); ok || err != nil {
		t.Errorf("none: %v %v", ok, err)
	}
	legacy := b(`{"v":1,"pr":"p","write_paths":["old.go"]}`)
	s, ok, err := LoadState(legacy)
	if err != nil || !ok || !slices.Equal(s.WritePaths, []string{"old.go"}) || len(s.ObservedPaths) != 0 {
		t.Errorf("legacy state: %+v %v %v", s, ok, err)
	}
	stored, _ := json.Marshal(fold(ev(1, runrec.Doc{PR: "p", Mode: runrec.ModeCrash})))
	if s, ok, err := LoadState(b(string(stored))); !ok || err != nil || s.PR != "p" || s.Failures != 1 || s.V != StateVersion {
		t.Errorf("round trip: %+v %v %v", s, ok, err)
	}
	if _, ok, err := LoadState(b(`{"v":99}`)); !ok || err == nil {
		t.Error("a newer layout is an error, not a guess")
	}
	if _, ok, err := LoadState(b(`"garbled"`)); !ok || err == nil {
		t.Error("a garbled state is an error")
	}
}

// Stopped is the latest record's stopped implement run: any other record
// clears it, so a crash or timeout makes the next run fresh. The lead's
// answer keeps it.
func TestStepStopped(t *testing.T) {
	stop := ev(1, runrec.Doc{Mode: runrec.ModeInterrupted, Model: "claude:m", Session: "s-1"})
	want := &Stopped{Model: "claude:m", Session: "s-1"}
	for _, c := range []struct {
		name string
		s    State
		want *Stopped
	}{
		{"stopped", fold(stop), want},
		{"the lead's answer keeps it", fold(stop, answer("Go on.")), want},
		{"stopped with no session", fold(ev(1, runrec.Doc{Mode: runrec.ModeInterrupted, Model: "claude:m"})), nil},
		{"a crash clears it", fold(stop, ev(2, runrec.Doc{Mode: runrec.ModeCrash})), nil},
		{"a timeout clears it", fold(stop, ev(2, runrec.Doc{Mode: runrec.ModeTimeout})), nil},
		{"an implement run clears it", fold(stop, ev(2, runrec.Doc{Skill: runrec.SkillImplement, Outcome: beadtype.StageCI})), nil},
		{"a plan run clears it", fold(stop, ev(2, runrec.Doc{Skill: runrec.SkillPlan})), nil},
		{"a later stop replaces it", fold(stop, ev(2, runrec.Doc{Mode: runrec.ModeInterrupted, Model: "claude:m", Session: "s-2"})), &Stopped{Model: "claude:m", Session: "s-2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if (c.s.Stopped == nil) != (c.want == nil) || c.s.Stopped != nil && *c.s.Stopped != *c.want {
				t.Errorf("Stopped = %+v, want %+v", c.s.Stopped, c.want)
			}
		})
	}
}

// A hand-up's reason reaches the next implement run's brief, and only that one.
func TestStepHandedUp(t *testing.T) {
	up := ev(1, runrec.Doc{Skill: runrec.SkillImplement, Implement: &contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeAdvanced, Advanced: "races"}}})
	if s := fold(up); s.HandedUp != "races" {
		t.Fatalf("after the hand-up: %q", s.HandedUp)
	}
	if s := fold(up, ev(2, runrec.Doc{Mode: runrec.ModeInterrupted})); s.HandedUp != "races" {
		t.Errorf("an interruption dropped it: %q", s.HandedUp)
	}
	if s := fold(up, ev(2, runrec.Doc{Skill: runrec.SkillImplement, Implement: &contract.Implement{Outcome: contract.Outcome{Kind: "done"}}})); s.HandedUp != "" {
		t.Errorf("the next implement run kept it: %q", s.HandedUp)
	}
}

// A reshape's reason stays across refinement and interruptions so a second
// reshape escalates naming both reasons; the lead's answer starts it over.
func TestStepReshaped(t *testing.T) {
	first := ev(1, runrec.Doc{Skill: runrec.SkillImplement, Outcome: ColShaping,
		Implement: &contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "sqlite.go is gone"}}})
	refined := ev(2, runrec.Doc{Skill: runrec.SkillRefine, Mode: "ready", Outcome: "ready"})
	interrupted := ev(3, runrec.Doc{Mode: runrec.ModeInterrupted})
	secondEsc := ev(4, runrec.Doc{Skill: runrec.SkillImplement, Outcome: beadtype.NeedsHuman,
		Implement: &contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "new signature"}}})
	cases := []struct {
		name string
		es   []Event
		want string
	}{
		{"first reshape records reason", []Event{first}, "sqlite.go is gone"},
		{"refinement keeps reason", []Event{first, refined}, "sqlite.go is gone"},
		{"interruption keeps reason", []Event{first, refined, interrupted}, "sqlite.go is gone"},
		{"second reshape escalation keeps first reason", []Event{first, refined, secondEsc}, "sqlite.go is gone"},
		{"lead answer clears reason", []Event{first, refined, secondEsc, answer("Fix it.")}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := fold(c.es...).Reshaped; got != c.want {
				t.Errorf("Reshaped = %q, want %q", got, c.want)
			}
		})
	}
}

// A plan record sets the planner's questions; the lead's answers for it
// count a round and wait for the planner, through a failed replan too.
func TestStepPlanning(t *testing.T) {
	q := []contract.Question{{Ask: "CSV or JSON?"}}
	filed := ev(1, runrec.Doc{Skill: runrec.SkillPlan, Mode: "plan", Planning: q})
	replan := Event{Answer: "1. CSV or JSON? CSV", Replan: true}
	failed := ev(3, runrec.Doc{Mode: runrec.ModeReplan, Handoff: "the planner ran past the timeout"})
	changed := ev(4, runrec.Doc{Skill: runrec.SkillPlan, Mode: "change"})
	// A plan record written before the rename from "groom" to "change".
	groomed := ev(4, runrec.Doc{Skill: runrec.SkillPlan, Mode: "groom"})
	for _, tt := range []struct {
		name             string
		es               []Event
		planning, rounds int
		answer, failed   string
	}{
		{"filed", []Event{filed}, 1, 0, "", ""},
		{"answered", []Event{filed, replan}, 1, 1, "1. CSV or JSON? CSV", ""},
		{"replan failed", []Event{filed, replan, failed}, 1, 1, "1. CSV or JSON? CSV", "the planner ran past the timeout"},
		{"sent again", []Event{filed, replan, failed, replan}, 1, 2, "1. CSV or JSON? CSV\n\n1. CSV or JSON? CSV", ""},
		{"replanned", []Event{filed, replan, failed, changed}, 0, 1, "", ""},
		// For records written before the rename from "groom" to "change".
		{"replanned before the rename", []Event{filed, replan, failed, groomed}, 0, 1, "", ""},
		{"sent again unchanged", []Event{filed, replan, failed, {Replan: true}}, 1, 1, "1. CSV or JSON? CSV", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := fold(tt.es...)
			if len(s.Planning) != tt.planning || s.PlanRounds != tt.rounds || s.Answer != tt.answer || s.ReplanFailed != tt.failed {
				t.Errorf("%+v", s)
			}
		})
	}
}

func TestStepDiscovered(t *testing.T) {
	impl := func(m int, fs ...runrec.Filed) Event {
		return ev(m, runrec.Doc{Skill: runrec.SkillImplement, Discovered: fs})
	}
	a, b := runrec.Filed{Title: "Rename The Helper", ID: "x-1"}, runrec.Filed{Title: "Drop the flag", ID: "x-2"}
	cases := []struct {
		name string
		s    State
		want map[string]string
	}{
		{"none filed", fold(impl(1)), nil},
		{"by lowercased title", fold(impl(1, a)), map[string]string{"rename the helper": "x-1"}},
		{"rounds add up, others keep them", fold(impl(1, a), ev(2, runrec.Doc{Mode: runrec.ModeCI}), impl(3, b), answer("ok")),
			map[string]string{"rename the helper": "x-1", "drop the flag": "x-2"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if len(c.s.Discovered) != len(c.want) {
				t.Fatalf("%v, want %v", c.s.Discovered, c.want)
			}
			for k, v := range c.want {
				if c.s.Discovered[k] != v {
					t.Errorf("%v, want %v", c.s.Discovered, c.want)
				}
			}
		})
	}
}

func TestStepObservedPaths(t *testing.T) {
	s := State{PR: "p", WritePaths: []string{"planned.go"}, ObservedPaths: []string{"current.go"}}
	implement := func(kind, outcome string, paths ...string) runrec.Doc {
		return runrec.Doc{
			Skill: runrec.SkillImplement, PR: s.PR, Outcome: outcome, ObservedPaths: paths,
			Implement: &contract.Implement{Outcome: contract.Outcome{Kind: kind}},
		}
	}
	for _, tc := range []struct {
		name   string
		record runrec.Doc
		want   []string
	}{
		{name: "published", record: implement(contract.OutcomeDone, beadtype.StageCI, "next.go"), want: []string{"next.go"}},
		{name: "empty diff", record: implement(contract.OutcomeDone, beadtype.StageCI)},
		{name: "workflow held", record: implement(contract.OutcomeDone, beadtype.NeedsHuman), want: s.ObservedPaths},
		{name: "flaky", record: implement(contract.OutcomeFlaky, beadtype.StageCI), want: s.ObservedPaths},
		{name: "review", record: runrec.Doc{Skill: runrec.SkillReview, PR: s.PR}, want: s.ObservedPaths},
		{name: "different PR", record: runrec.Doc{Skill: runrec.SkillReview, PR: "other"}},
		{name: "missing PR", record: runrec.Doc{Mode: runrec.ModeNoPR, Outcome: beadtype.StageImplement}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Step(s, ev(1, tc.record))
			if !slices.Equal(got.ObservedPaths, tc.want) || !slices.Equal(got.WritePaths, s.WritePaths) {
				t.Errorf("observed %v, estimated %v, want %v and %v", got.ObservedPaths, got.WritePaths, tc.want, s.WritePaths)
			}
		})
	}
}
