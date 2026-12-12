package pipeline

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func policy() Policy {
	return Policy{Models: config.DefaultModels(), DefaultBranch: "main", MergeMethods: []string{"merge"}, StuckAfter: 24 * time.Hour,
		Backends: map[string]bool{"claude": true, "agy": true}}
}

func bead(id, stage string, labels ...string) *beadtype.Bead {
	return &beadtype.Bead{ID: id, Title: id, Status: "open", Priority: 2, CreatedAt: t0, Labels: append([]string{stage}, labels...)}
}

// rec is a record event, from "key: value" lines.
func rec(at time.Time, lines ...string) Event {
	f := map[string]string{}
	for _, ln := range lines {
		k, v, _ := strings.Cut(ln, ":")
		f[k] = strings.TrimSpace(v)
	}
	w := runrec.Write{Run: f["run"], Skill: f["skill"], Mode: f["mode"], Model: f["model"], Session: f["session"],
		Outcome: f["outcome"], PR: f["pr"], Head: f["head"], Handoff: f["handoff"]}
	if v := f["verdict"]; v != "" {
		round, _ := strconv.Atoi(f["round"])
		w.Review = &contract.ReviewRecord{Verdict: v, Round: round}
	}
	if c := f["flaky"]; c != "" {
		w.Implement = &contract.Implement{Outcome: contract.Outcome{Kind: "flaky", Flaky: &contract.Flaky{Checks: strings.Split(c, " | "), Evidence: f["handoff"]}}}
		if b := f["on_base"]; b != "" {
			w.Implement.Outcome.Flaky.OnBase = strings.Split(b, " | ")
		}
	}
	if k := f["rerun"]; k != "" {
		w.Rerun = &runrec.Rerun{Kind: k, Checks: strings.Split(f["checks"], " | ")}
	}
	if q := f["question"]; q != "" {
		w.Question = &contract.Question{Proposal: q, Ask: q}
	}
	return recW(at, w)
}

// recW is the event of a record written at.
func recW(at time.Time, w runrec.Write) Event {
	d := w.Doc()
	return Event{At: at, Record: &d}
}

func hist(es ...Event) []Event { return es }

// st is the state the records leave.
func st(es ...Event) State { return fold(es...) }

func pr(head string) *ghtype.PR {
	return &ghtype.PR{Number: 7, URL: "https://github.com/o/r/pull/7", State: "OPEN", HeadRefName: "bead/x", HeadRefOid: head, Mergeable: "MERGEABLE"}
}

func TestDecideCI(t *testing.T) {
	cases := []struct {
		name string
		v    View
		want string
	}{
		{"pass", View{PR: pr("a"), CI: ghtype.CI{State: "pass"}}, "Move:stage:review"},
		{"fail", View{PR: pr("a"), CI: ghtype.CI{State: "fail", Failed: []ghtype.Check{{Name: "test"}}}, Main: ghtype.CI{State: "pass"}}, "Move:stage:changes"},
		{"red, main not read", View{PR: pr("a"), CI: ghtype.CI{State: "fail", Failed: []ghtype.Check{{Name: "test"}}}}, "Wait"},
		{"pending", View{PR: pr("a"), CI: ghtype.CI{State: "pending"}}, "Wait"},
		{"no PR", View{}, "Move:stage:implement"},
		{"merged by hand", View{PR: &ghtype.PR{State: "MERGED"}}, "PostMerge"},
		{"closed without merging", View{PR: &ghtype.PR{State: "CLOSED"}}, "Drop"},
		{"conflict found early", View{PR: &ghtype.PR{State: "OPEN", Mergeable: "CONFLICTING"}, CI: ghtype.CI{State: "pass"}}, "Move:stage:changes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.v.Bead = bead("b", beadtype.StageCI)
			c.v.State = st()
			if got := describe(Decide(c.v, policy())); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// A bead waiting on the lead is closed out when its PR merged or closed
// meanwhile, and keeps waiting otherwise.
func TestWaitingPR(t *testing.T) {
	cases := []struct {
		name  string
		state string
		want  Action
	}{
		{"merged by hand", "MERGED", PostMerge{}},
		{"closed without merging", "CLOSED", Drop{Reason: "PR https://github.com/o/r/pull/7 was closed without merging"}},
		{"open", "OPEN", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pr("a")
			p.State = c.state
			if got := WaitingPR(p); got != c.want {
				t.Errorf("got %#v, want %#v", got, c.want)
			}
		})
	}
	if got := WaitingPR(nil); got != nil {
		t.Errorf("no PR: got %#v, want nil", got)
	}
}

// A bead past implement with no PR goes back to implement once on its own;
// the lead is asked only when it comes back without one again, and the
// lead's answer sends it back once more.
func TestNoPR(t *testing.T) {
	sentBack := rec(t0, "run: d", "skill: dispatcher", "mode: no-pr", "outcome: stage:implement")
	asked := rec(t0, "run: d", "skill: dispatcher", "mode: no-pr", "outcome: needs-human")
	author := rec(t0, "run: r", "skill: implement-bead", "mode: new", "model: claude:claude-opus-5-5")
	cases := []struct {
		name  string
		stage string
		h     []Event
		want  string
	}{
		{"ci, first time: back to implement", beadtype.StageCI, hist(), "Move:stage:implement"},
		{"review, first time: back to implement", beadtype.StageReview, hist(), "Move:stage:implement"},
		{"again after a new run: lead", beadtype.StageCI, hist(sentBack, author), "Escalate"},
		{"again at review: lead", beadtype.StageReview, hist(sentBack, author), "Escalate"},
		{"after the lead's answer: back to implement", beadtype.StageCI, hist(sentBack, author, asked, leadRec("Try again.")), "Move:stage:implement"},
		{"the escalation itself is no send-back", beadtype.StageCI, hist(asked), "Move:stage:implement"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Decide(View{Bead: bead("b", c.stage), State: fold(c.h...)}, policy())
			if describe(got) != c.want {
				t.Errorf("got %s, want %s", describe(got), c.want)
			}
			if m, ok := got.(Move); ok && (m.From != c.stage || m.Mode != runrec.ModeNoPR || m.Handoff == "") {
				t.Errorf("%+v", m)
			}
		})
	}
	// The merge line treats a missing PR the same way.
	v := line("a", "a1", "a1", t0, true)
	v.PR = nil
	if got := describe(MergeLine([]View{v}, nil, policy(), t0)["a"]); got != "Move:stage:implement" {
		t.Errorf("merge line: %s", got)
	}
}

func TestConflictHandoffAsksForUpdate(t *testing.T) {
	v := View{Bead: bead("b", beadtype.StageReview), State: st(), PR: &ghtype.PR{State: "OPEN", Mergeable: "CONFLICTING"}}
	m := Decide(v, policy()).(Move)
	if !strings.HasPrefix(m.Handoff, "update from main") {
		t.Fatalf("handoff %q", m.Handoff)
	}
}

func TestChangesResumesAuthor(t *testing.T) {
	w := runrec.Write{Run: "r1", Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5", Session: "s-1", PR: "https://github.com/o/r/pull/7",
		Implement: &contract.Implement{Outcome: contract.Outcome{Kind: "done"}}}
	h := hist(recW(t0, w))
	s := Decide(View{Bead: bead("b", beadtype.StageChanges), State: fold(h...)}, policy()).(Start)
	if s.Model != "claude:claude-sonnet-5-5" || s.Session != "s-1" || s.Mode != "changes" {
		t.Fatalf("%+v", s)
	}
}

func TestChangesReason(t *testing.T) {
	disp := func(mode, handoff string) Event {
		return rec(t0, "run: d", "skill: dispatcher", "mode: "+mode, "handoff: "+handoff)
	}
	cases := []struct {
		name string
		h    []Event
		want string
	}{
		{"review", hist(rec(t0, "run: r", "skill: review-pr", "verdict: changes"), disp("crash", "x")), ChangesReview},
		{"ci", hist(rec(t0, "run: r", "skill: review-pr"), disp("ci", "CI failed"), disp("rerun", "reran")), ChangesCI},
		{"update", hist(disp("update", "update from main: ...")), ChangesUpdate},
		{"re-review is no reason", hist(disp("merge", "re-review: the PR head ...")), ""},
		{"none", hist(), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := fold(c.h...).Changes; got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// A changes run on a bead handed up since its author wrote starts fresh on
// the advanced models instead of resuming the author's default-model session.
func TestChangesRunHandedUp(t *testing.T) {
	p := policy()
	p.Models.Implement, p.Models.ImplementAdvanced = config.ModelList{"claude:claude-sonnet-5-5"}, config.ModelList{"claude:claude-opus-5-5"}
	author := State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}}
	for _, c := range []struct {
		name        string
		labels      []string
		model, sess string
	}{
		{"default bead resumes", nil, "claude:claude-sonnet-5-5", "s-1"},
		{name: "new pin overrides the author", labels: []string{"model:agy:gemini-4"}, model: "agy:gemini-4"},
		{name: "new effort applies to changes", labels: []string{"model:claude:claude-sonnet-5-5@high"}, model: "claude:claude-sonnet-5-5@high"},
		{"handed up starts fresh", []string{beadtype.TierAdvanced}, "claude:claude-opus-5-5", ""},
		{"pinned keeps the author", []string{beadtype.TierAdvanced, "model:claude:claude-sonnet-5-5"}, "claude:claude-sonnet-5-5", "s-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := View{Bead: bead("b", beadtype.StageChanges, c.labels...), State: author}
			model, sess, ok := ChangesRun(v, p)
			if !ok || model != c.model || sess != c.sess {
				t.Errorf("ChangesRun = %q, %q, %v; want %q, %q, true", model, sess, ok, c.model, c.sess)
			}
		})
	}
}

// A run whose models are all paused waits; the review still makes the moves
// that need no run.
func TestDecideWaitsWhenAllPaused(t *testing.T) {
	paused := map[string]config.Limit{"claude": {}}
	author := rec(t0, "run: r1", "skill: implement-bead", "model: claude:claude-opus-5-5", "session: s-1", "pr: https://github.com/o/r/pull/7")
	for _, c := range []struct {
		name string
		v    View
		want string
	}{
		{"implement", View{Bead: bead("b", beadtype.StageImplement)}, "Wait"},
		{"changes, author paused", View{Bead: bead("b", beadtype.StageChanges), State: fold(author)}, "Wait"},
		{
			name: "pin on a paused model precludes a different author",
			v: View{
				Bead:  bead("b", beadtype.StageChanges, "model:claude:opus"),
				State: State{Author: &Author{Model: "agy:g", Session: "s"}},
			},
			want: "Wait",
		},
		{"review", View{Bead: bead("b", beadtype.StageReview), State: fold(author), PR: pr("a")}, "Wait"},
		{"review, CI running: still moves", View{Bead: bead("b", beadtype.StageReview), State: fold(author), PR: pr("a"), CI: ghtype.CI{State: "pending"}}, "Move:stage:ci"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.v.Paused = paused
			if got := describe(Decide(c.v, policy())); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestReviewApprovalKeepsFirstPlace(t *testing.T) {
	u := "https://github.com/o/r/pull/7"
	h := hist(
		rec(t0, "run: r1", "skill: review-pr", "pr: "+u, "head: a1", "verdict: merge"),
		rec(t0.Add(time.Hour), "run: d1", "skill: dispatcher", "mode: merge", "pr: "+u),
		rec(t0.Add(2*time.Hour), "run: r2", "skill: review-pr", "pr: "+u, "head: a1", "verdict: changes"),
		rec(t0.Add(3*time.Hour), "run: r3", "skill: implement-bead", "pr: "+u, "head: a2"),
		rec(t0.Add(4*time.Hour), "run: r4", "skill: review-pr", "pr: "+u, "head: a3", "verdict: none"),
		rec(t0.Add(5*time.Hour), "run: r5", "skill: review-pr", "pr: "+u, "head: a2", "verdict: merge"),
	)
	a := ReviewApproval(fold(h...), u)
	if !a.Since.Equal(t0) || a.Reviewed != "a2" {
		t.Fatalf("%+v", a)
	}
	h2 := hist(rec(t0, "run: r1", "skill: review-pr", "pr: "+u, "head: a1", "verdict: merge"),
		rec(t0.Add(time.Hour), "run: r2", "skill: review-pr", "pr: "+u, "head: a2", "verdict: changes"))
	if ReviewApproval(fold(h2...), u).Reviewed != "" {
		t.Fatal("a later changes verdict withdraws the approval")
	}
}

func describe(a Action) string {
	switch x := a.(type) {
	case Move:
		return "Move:" + x.To
	case Wait:
		return "Wait"
	case Start:
		return "Start"
	case Escalate:
		return "Escalate"
	case PostMerge:
		return "PostMerge"
	case Drop:
		return "Drop"
	case UpdateBranch:
		return "UpdateBranch"
	case RestartChecks:
		return "RestartChecks:" + x.Method
	case Merge:
		return "Merge"
	case Enqueue:
		return "Enqueue"
	case ReadyToMerge:
		return "ReadyToMerge"
	case Rerun:
		return "Rerun:" + x.Kind
	case WithFollowups:
		return "Followups+" + describe(x.Then)
	}
	return "?"
}

// A changes run resumes the author's session only on the author's provider,
// and starts fresh on another model when the author's provider is paused or
// has no backend.
func TestChangesRun(t *testing.T) {
	p := policy()
	p.Models.Implement = config.ModelList{"claude:claude-opus-5-5", "agy:gemini-4"}
	author := func(model, session string) State { return State{Author: &Author{Model: model, Session: session}} }
	for _, c := range []struct {
		name           string
		s              State
		paused         map[string]config.Limit
		model, session string
		ok             bool
	}{
		{"same provider resumes", author("claude:claude-sonnet-5-5", "s-1"), nil, "claude:claude-sonnet-5-5", "s-1", true},
		{"no session to resume", author("claude:claude-sonnet-5-5", ""), nil, "claude:claude-sonnet-5-5", "", true},
		{"no author", State{}, nil, "claude:claude-opus-5-5", "", true},
		{"author with no model", author("none", "s-1"), nil, "claude:claude-opus-5-5", "", true},
		{"author with unsupported effort", author("claude:opus@none", "s-1"), nil, "claude:claude-opus-5-5", "", true},
		{"unpinned record: fallback model, fresh session", author("sonnet", "s-1"), nil, "claude:claude-opus-5-5", "", true},
		{"author's provider paused: another model, fresh session", author("claude:claude-sonnet-5-5", "s-1"), map[string]config.Limit{"claude": {}}, "agy:gemini-4", "", true},
		{"author up, the rest paused: the author", author("claude:claude-sonnet-5-5", "s-1"), map[string]config.Limit{"agy": {}}, "claude:claude-sonnet-5-5", "s-1", true},
		{"everything paused", author("claude:claude-sonnet-5-5", "s-1"), map[string]config.Limit{"claude": {}, "agy": {}}, "", "", false},
		{"author's provider has no backend: fallback model, fresh session", author("ollama:llama-5", "s-1"), nil, "claude:claude-opus-5-5", "", true},
		{"a stopped run resumes before the author", State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}, Stopped: &Stopped{Model: "agy:gemini-4", Session: "s-2"}}, nil, "agy:gemini-4", "s-2", true},
		{"a stopped run's provider paused: the author", State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}, Stopped: &Stopped{Model: "agy:gemini-4", Session: "s-2"}}, map[string]config.Limit{"agy": {}}, "claude:claude-sonnet-5-5", "s-1", true},
		{"a stopped run's provider has no backend: the author", State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}, Stopped: &Stopped{Model: "ollama:llama-5", Session: "s-2"}}, nil, "claude:claude-sonnet-5-5", "s-1", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := View{Bead: bead("b", beadtype.StageChanges), State: c.s, Paused: c.paused}
			if mod, s, ok := ChangesRun(v, p); mod != c.model || s != c.session || ok != c.ok {
				t.Errorf("ChangesRun = %q, %q, %v; want %q, %q, %v", mod, s, ok, c.model, c.session, c.ok)
			}
		})
	}
}

func TestResumeSession(t *testing.T) {
	for _, c := range []struct{ name, recorded, model, want string }{
		{"same provider", "claude:claude-sonnet-5-5", "claude:claude-opus-5-5", "s-1"},
		{"other provider", "codex:gpt-5", "claude:claude-opus-5-5", ""},
		{"unpinned record", "sonnet", "claude:claude-sonnet-5-5", ""},
		{"unpinned model", "claude:claude-sonnet-5-5", "sonnet", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := State{Author: &Author{Model: c.recorded, Session: "s-1"}}
			if got := ResumeSession(s, c.model); got != c.want {
				t.Errorf("ResumeSession = %q, want %q", got, c.want)
			}
		})
	}
	if got := ResumeSession(State{}, "claude:claude-opus-5-5"); got != "" {
		t.Errorf("no author: %q", got)
	}
}

// A new implement run resumes the run a restart or a usage limit stopped,
// on its model, unless that model's provider is paused or has no backend, the stopped run is
// unpinned, or the lead's model: label names another model.
func TestDecideResumesStoppedRun(t *testing.T) {
	p := policy()
	p.Models.Implement = config.ModelList{"claude:claude-opus-5-5"}
	stopped := State{Stopped: &Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"}}
	fresh := Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-opus-5-5"}
	for _, c := range []struct {
		name   string
		b      *beadtype.Bead
		s      State
		paused map[string]config.Limit
		want   Action
	}{
		{"resumes", bead("b", beadtype.StageImplement), stopped, nil,
			Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5", Session: "s-1"}},
		{"nothing stopped", bead("b", beadtype.StageImplement), State{}, nil, fresh},
		{name: "promoted since interruption", b: bead("b", beadtype.StageImplement, beadtype.TierAdvanced), s: stopped,
			want: Start{Skill: runrec.SkillImplement, Mode: "new", Model: p.Models.ImplementAdvanced.First()}},
		{"provider paused", bead("b", beadtype.StageImplement), State{Stopped: &Stopped{Model: "agy:gemini-4", Session: "s-1"}}, map[string]config.Limit{"agy": {}}, fresh},
		{"unpinned model", bead("b", beadtype.StageImplement), State{Stopped: &Stopped{Model: "sonnet", Session: "s-1"}}, nil, fresh},
		{"provider has no backend", bead("b", beadtype.StageImplement), State{Stopped: &Stopped{Model: "ollama:llama-5", Session: "s-1"}}, nil, fresh},
		{"label names another model", bead("b", beadtype.StageImplement, "model:claude:claude-opus-5-5"), stopped, nil, fresh},
		{"label names the same model", bead("b", beadtype.StageImplement, "model:claude:claude-sonnet-5-5"), stopped, nil,
			Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5", Session: "s-1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Decide(View{Bead: c.b, State: c.s, Paused: c.paused}, p); got != c.want {
				t.Errorf("Decide = %+v, want %+v", got, c.want)
			}
		})
	}
}
