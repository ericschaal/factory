package pipeline

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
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
	crash := ev(1, runrec.Doc{Mode: runrec.ModeCrash})
	timeout := ev(2, runrec.Doc{Mode: runrec.ModeTimeout})
	limit := ev(3, runrec.Doc{Mode: runrec.ModeInterrupted})
	ci := ev(4, runrec.Doc{Mode: runrec.ModeCI})
	cases := []struct {
		name string
		s    State
		want int
	}{
		{"crash and timeout count", fold(crash, timeout), 2},
		{"an interruption is no failure and no progress", fold(crash, limit, timeout), 2},
		{"any other record is progress", fold(crash, ci, timeout), 1},
		{"the lead's answer starts over", fold(crash, timeout, answer("Retry.")), 0},
	}
	for _, c := range cases {
		if c.s.Failures != c.want {
			t.Errorf("%s: %d, want %d", c.name, c.s.Failures, c.want)
		}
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
		{"an implement run clears it", fold(review, ev(2, runrec.Doc{Skill: runrec.SkillImplement})), "", ""},
		{"a plan run leaves it", fold(review, ev(2, runrec.Doc{Skill: runrec.SkillPlan})), ChangesReview, ""},
		{"answers since the last skill run", fold(answer("old"), review, answer("A."), ev(2, runrec.Doc{Mode: runrec.ModeMerge}), answer(" B. ")), "", "A.\n\nB."},
	}
	for _, c := range cases {
		if c.s.Changes != c.changes || c.s.Answer != c.answ {
			t.Errorf("%s: changes %q answer %q", c.name, c.s.Changes, c.s.Answer)
		}
	}
}

func TestStepAuthor(t *testing.T) {
	flaky := &contract.Flaky{Checks: []string{"test"}, Evidence: "races"}
	s := fold(ev(1, runrec.Doc{Skill: runrec.SkillImplement, Model: "opus", Session: "s-1", Head: "h1", PR: "p",
		Implement: &contract.Implement{Outcome: "flaky", Flaky: flaky}}))
	if s.Author.Model != "opus" || ResumeSession(s) != "s-1" || s.PR != "p" || s.FlakyAt("h1") != flaky || s.FlakyAt("h2") != nil {
		t.Fatalf("%+v", s.Author)
	}
	s = Step(s, ev(2, runrec.Doc{Skill: runrec.SkillImplement, Model: "opus", Session: "unknown", Head: "h2", Implement: &contract.Implement{Outcome: "done"}}))
	if ResumeSession(s) != "" || s.FlakyAt("h2") != nil || s.PR != "p" {
		t.Fatalf("%+v", s.Author)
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
	fs := []contract.Followup{{Title: "F"}}
	merge := rev(3, "p1", "h2", "merge")
	merge.Record.Review.Followups = fs
	s := fold(rev(1, "p1", "h1", "changes", 1, 4), merge, rev(5, "p1", "h3", "changes", 4), rev(6, "p1", "h3", "none"), rev(7, "", "h3", "changes"))
	r := s.ReviewOf("p1")
	if r.Changes != 2 || r.Head != "h3" || r.Verdict != "changes" || r.LastItem != 4 || len(r.Items) != 1 || !r.Since.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("%+v", r)
	}
	if a := ReviewApproval(s, "p1"); a.Reviewed != "" || !a.Since.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("sent back after approval: %+v", a)
	}
	if len(s.Followups) != 1 || len(MergeFollowups(s, "b", "p1")) != 1 {
		t.Errorf("followups %+v", s.Followups)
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

// Fold reads every record, takes plain comments from people as answers, and
// skips a factory run's comment that is not a record.
func TestFold(t *testing.T) {
	crash := runrec.Write{Run: "factory-1", Mode: runrec.ModeCrash}.String()
	h := runrec.NewHistory([]runrec.Comment{
		{Author: "factory-1", Text: crash},
		{Author: "factory-2", Text: "factory-run v2\n{garbled"},
		{Author: "factory-dispatcher", Text: crash},
	})
	if s := Fold(h); s.Failures != 2 || s.Answer != "" {
		t.Errorf("garbled: %+v", s)
	}
	h.Comments = append(h.Comments, runrec.Comment{Author: "Eric", Text: "Retry."})
	h.Records = append(h.Records, nil)
	if s := Fold(h); s.Failures != 0 || s.Answer != "Retry." {
		t.Errorf("answered: %+v", s)
	}
	if s := Fold(nil); s.PR != "" {
		t.Error("nil history")
	}
}

func TestLoadState(t *testing.T) {
	b := func(raw string) *beads.Bead {
		bd := &beads.Bead{ID: "b"}
		if raw != "" {
			bd.Metadata = map[string]json.RawMessage{beads.MetaKey: json.RawMessage(raw)}
		}
		return bd
	}
	if _, ok, err := LoadState(b("")); ok || err != nil {
		t.Errorf("none: %v %v", ok, err)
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
