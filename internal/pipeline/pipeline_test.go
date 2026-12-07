package pipeline

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func policy() Policy {
	return Policy{Models: config.DefaultRepo().Models, DefaultBranch: "main", MergeMethods: []string{"merge"}, StuckAfter: 24 * time.Hour,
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
		w.Implement = &contract.Implement{Outcome: "flaky", Flaky: &contract.Flaky{Checks: strings.Split(c, " | "), Evidence: f["handoff"]}}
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
		Implement: &contract.Implement{Outcome: "done"}}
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

func TestImplementModel(t *testing.T) {
	m := policy().Models
	m.Implement, m.ImplementAdvanced = config.ModelList{"claude:claude-sonnet-5-5"}, config.ModelList{"claude:claude-opus-5-5"}
	crashed := fold(rec(t0, "run: r1", "skill: dispatcher", "mode: crash"))
	for _, c := range []struct {
		name   string
		v      View
		want   string
		wantOK bool
	}{
		{"default", View{Bead: bead("b", beadtype.StageImplement), State: st()}, "claude:claude-sonnet-5-5", true},
		{"size:m stays default", View{Bead: bead("b", beadtype.StageImplement, "size:m"), State: st()}, "claude:claude-sonnet-5-5", true},
		{"retry stays default", View{Bead: bead("b", beadtype.StageImplement), State: crashed}, "claude:claude-sonnet-5-5", true},
		{"advanced", View{Bead: bead("b", beadtype.StageImplement, beadtype.TierAdvanced), State: st()}, "claude:claude-opus-5-5", true},
		{"label", View{Bead: bead("b", beadtype.StageImplement, "model:claude:claude-fable-5-2"), State: crashed}, "claude:claude-fable-5-2", true},
		{"label over advanced", View{Bead: bead("b", beadtype.StageImplement, beadtype.TierAdvanced, "model:claude:claude-fable-5-2"), State: st()}, "claude:claude-fable-5-2", true},
		{"advanced paused waits", View{Bead: bead("b", beadtype.StageImplement, beadtype.TierAdvanced), Paused: map[string]config.Limit{"claude": {}}}, "", false},
		{"label on a paused provider", View{Bead: bead("b", beadtype.StageImplement, "model:claude:claude-fable-5-2"), Paused: map[string]config.Limit{"claude": {}}}, "claude:claude-fable-5-2", true},
		{"list paused", View{Bead: bead("b", beadtype.StageImplement), Paused: map[string]config.Limit{"claude": {}}}, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := ImplementModel(c.v, m); got != c.want || ok != c.wantOK {
				t.Errorf("ImplementModel = %q, %v; want %q, %v", got, ok, c.want, c.wantOK)
			}
		})
	}
}

func TestCanHandUp(t *testing.T) {
	two := policy().Models
	two.Implement, two.ImplementAdvanced = config.ModelList{"claude:claude-sonnet-5-5"}, config.ModelList{"claude:claude-opus-5-5"}
	same := two
	same.ImplementAdvanced = two.Implement
	overlap := two
	overlap.Implement = config.ModelList{"claude:claude-sonnet-5-5", "claude:claude-opus-5-5"}
	const sonnet, opus = "claude:claude-sonnet-5-5", "claude:claude-opus-5-5"
	for _, c := range []struct {
		name  string
		b     *beadtype.Bead
		m     config.Models
		model string
		want  bool
	}{
		{"default bead", bead("b", beadtype.StageImplement), two, sonnet, true},
		{"already advanced", bead("b", beadtype.StageImplement, beadtype.TierAdvanced), two, sonnet, false},
		{"pinned", bead("b", beadtype.StageImplement, "model:claude:claude-fable-5-2"), two, sonnet, false},
		{"same lists", bead("b", beadtype.StageImplement), same, sonnet, false},
		{"overlapping lists, default model", bead("b", beadtype.StageImplement), overlap, sonnet, true},
		{"overlapping lists, advanced model", bead("b", beadtype.StageImplement), overlap, opus, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := CanHandUp(c.b, c.m, c.model); got != c.want {
				t.Errorf("CanHandUp = %v, want %v", got, c.want)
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

// A model: label no backend can run escalates, naming the label, instead of
// starting a run that cannot launch.
func TestDecideModelLabel(t *testing.T) {
	author := State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}}
	for _, stage := range []string{beadtype.StageImplement, beadtype.StageChanges} {
		for _, c := range []struct {
			name, label string
			start       string // the Start's model; "" wants Escalate
			why         string // in the question, when it escalates
		}{
			{"no provider", "model:opus", "", "names no provider"},
			{"unknown provider", "model:codex:gpt-5", "", `provider "codex" has no agent backend`},
			{"empty model id", "model:claude:", "", "names no model id"},
			{"known provider", "model:claude:claude-fable-5-2", "claude:claude-fable-5-2", ""},
		} {
			t.Run(stage+"/"+c.name, func(t *testing.T) {
				v := View{Bead: bead("b", stage, c.label), State: st()}
				if stage == beadtype.StageChanges && c.start == "" {
					v.State = author // a resumable author does not hide a bad label
				}
				got := Decide(v, policy())
				if c.start != "" {
					if s, ok := got.(Start); !ok || s.Model != c.start {
						t.Fatalf("Decide = %s, want Start on %s", describe(got), c.start)
					}
					return
				}
				e, ok := got.(Escalate)
				if !ok || e.Question == nil {
					t.Fatalf("Decide = %s, want Escalate with a question", describe(got))
				}
				if e.Mode != runrec.ModeModel {
					t.Errorf("Mode = %q, want %q", e.Mode, runrec.ModeModel)
				}
				if q := e.Question.Text(); !strings.Contains(q, c.label) || !strings.Contains(q, c.why) {
					t.Errorf("question does not name %q and %q:\n%s", c.label, c.why, q)
				}
				if n := len(e.Question.Options); n < 2 {
					t.Errorf("question has %d options, want at least 2", n)
				}
				// The label is fixed by hand before the bead can run, so no option
				// (OK included) reopens it on its own.
				for i, o := range e.Question.Options {
					if o.Lead != contract.LeadActs {
						t.Errorf("option %c %q does not ask the lead to act first", 'A'+i, o.Choice)
					}
				}
			})
		}
	}
}

func TestPickModel(t *testing.T) {
	const a, b, c = "claude:a", "agy:b", "claude:c"
	const g, o = "agy:gemini-4-neon-low", "agy:claude-opus-5-5-high"
	geminiQuota := config.Limit{Model: g, Models: []string{"gemini-4-neon", "gemini-4-carbon"}}
	opusQuota := config.Limit{Model: o, Models: []string{"claude-opus-5-5", "claude-sonnet-5-5"}}
	long, recent := t0.Add(-time.Hour), t0
	for _, tc := range []struct {
		name      string
		list      []string
		paused    map[string]config.Limit
		lastStart map[string]time.Time
		avoid     []string
		want      string
		wantOK    bool
	}{
		{"never started: list order", []string{a, b}, nil, nil, nil, a, true},
		{"least recently started", []string{a, b}, nil, map[string]time.Time{a: recent, b: long}, nil, b, true},
		{"never started before started", []string{a, b}, nil, map[string]time.Time{a: long}, nil, b, true},
		{"ties in list order", []string{b, a}, nil, map[string]time.Time{a: long, b: long}, nil, b, true},
		{"paused provider dropped", []string{a, b}, map[string]config.Limit{"agy": {}}, map[string]time.Time{a: recent, b: long}, nil, a, true},
		{"paused drops every model of the provider", []string{a, c, b}, map[string]config.Limit{"claude": {}}, map[string]time.Time{b: recent}, nil, b, true},
		{"avoid preferred against", []string{a, b}, nil, map[string]time.Time{a: long, b: recent}, []string{a}, b, true},
		{"avoid when nothing else is left", []string{a, b}, map[string]config.Limit{"agy": {}}, nil, []string{a}, a, true},
		{"avoid only list", []string{a}, nil, nil, []string{a}, a, true},
		{"paused before avoid", []string{a, b, c}, map[string]config.Limit{"agy": {}}, map[string]time.Time{a: long, c: recent}, []string{a}, c, true},
		{"all paused", []string{a, b}, map[string]config.Limit{"claude": {}, "agy": {}}, nil, nil, "", false},
		{"another quota of the provider paused", []string{g, o}, map[string]config.Limit{"agy:Claude and GPT models": opusQuota}, map[string]time.Time{g: recent}, nil, g, true},
		{"its quota paused", []string{o, g}, map[string]config.Limit{"agy:Gemini Models": geminiQuota}, map[string]time.Time{g: long}, nil, o, true},
		{"the model that hit a quota paused", []string{"agy:gemini-9", o}, map[string]config.Limit{"agy:Gemini Models": {Model: "agy:gemini-9"}}, nil, nil, o, true},
		{"a provider-wide limit pauses every quota", []string{g, o}, map[string]config.Limit{"agy": {}}, nil, nil, "", false},
		{"a quota of another provider", []string{"claude:claude-opus-5-5"}, map[string]config.Limit{"agy:Claude and GPT models": opusQuota}, nil, nil, "claude:claude-opus-5-5", true},
		{"empty list", nil, nil, nil, nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PickModel(tc.list, tc.paused, tc.lastStart, tc.avoid)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("PickModel = %q, %v; want %q, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// The review prefers a model that wrote none of the bead's code, and falls
// back to the author's model, always in a fresh session.
func TestReviewModel(t *testing.T) {
	author := rec(t0, "run: r1", "skill: implement-bead", "model: claude:claude-opus-5-5", "session: s-1", "pr: https://github.com/o/r/pull/7")
	failover := rec(t0, "run: r2", "skill: implement-bead", "model: agy:gemini-4", "pr: https://github.com/o/r/pull/7")
	for _, c := range []struct {
		name   string
		review config.ModelList
		h      []Event
		paused map[string]config.Limit
		want   string
	}{
		{"one review model: the author's", config.ModelList{"claude:claude-opus-5-5"}, hist(author), nil, "claude:claude-opus-5-5"},
		{"two review models: not the author's", config.ModelList{"claude:claude-opus-5-5", "claude:claude-fable-5-2"}, hist(author), nil, "claude:claude-fable-5-2"},
		{"no review models: the default", nil, hist(author), nil, config.DefaultRepo().Models.Review.First()},
		{"every author avoided", config.ModelList{"claude:claude-opus-5-5", "agy:gemini-4", "claude:claude-fable-5-2"}, hist(author, failover), nil, "claude:claude-fable-5-2"},
		{"the other model paused: the author's", config.ModelList{"claude:claude-opus-5-5", "agy:gemini-4"}, hist(author), map[string]config.Limit{"agy": {}}, "claude:claude-opus-5-5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := policy().Models
			m.Review = c.review
			s, ok := Decide(View{Bead: bead("b", beadtype.StageReview), State: fold(c.h...), PR: pr("a"), Paused: c.paused}, Policy{Models: m}).(Start)
			if !ok || s.Skill != runrec.SkillReview || s.Model != c.want || s.Session != "" {
				t.Errorf("%+v, want a fresh review on %s", s, c.want)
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

// line builds a stage:merge view approved at reviewed, first verdict at since.
func line(id, head, reviewed string, since time.Time, valid bool) View {
	p := pr(head)
	p.URL = "https://github.com/o/r/pull/" + id
	return View{Bead: bead(id, beadtype.StageMerge), State: st(), PR: p, CI: ghtype.CI{State: "pass"}, Main: ghtype.CI{State: "pass"},
		Approval: Approval{Reviewed: reviewed, Since: since, Valid: valid}}
}

// A stage:merge bead that could not be observed may be the head: the line
// waits, so the next PR is neither merged, updated nor queued past it. A
// bead's own facts are still acted on.
func TestMergeLineHeldByUnobserved(t *testing.T) {
	cases := []struct {
		name   string
		queue  bool
		behind bool
		merged bool
		want   string // b's action
	}{
		{"would merge", false, false, false, "Merge"},
		{"would update", false, true, false, "UpdateBranch"},
		{"would queue", true, false, false, "Enqueue"},
		{"merged PR is closed out", false, false, true, "PostMerge"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.AutoMerge, p.MergeQueue = true, c.queue
			b := line("b", "b1", "b1", t0.Add(time.Minute), true)
			b.BaseAhead = c.behind
			if c.merged {
				b.PR.State = "MERGED"
			}
			if got := describe(MergeLine([]View{b}, nil, p, t0)["b"]); got != c.want {
				t.Fatalf("all observed: %s, want %s", got, c.want)
			}
			want := c.want
			if !c.merged {
				want = "Wait"
			}
			got := MergeLine([]View{b}, []string{"a"}, p, t0)["b"]
			if describe(got) != want {
				t.Fatalf("a unobserved: %s, want %s", describe(got), want)
			}
			if w, ok := got.(Wait); ok && !strings.Contains(w.Reason, "a could not be observed") {
				t.Errorf("reason %q does not name a", w.Reason)
			}
		})
	}
}

// The #120 case: two approved PRs; the first merges, the second falls behind
// and is updated; CI reruns on the clean update and it merges with no new review.
func TestMergeLinePR120(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	a := line("a", "a1", "a1", t0, true)
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	got := MergeLine([]View{b, a}, nil, p, t0)
	if describe(got["a"]) != "Merge" || describe(got["b"]) != "Wait" {
		t.Fatalf("tick 1: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	// a merged; b is now behind main.
	a.PR.State = "MERGED"
	b.BaseAhead = true
	got = MergeLine([]View{a, b}, nil, p, t0)
	if describe(got["a"]) != "PostMerge" || describe(got["b"]) != "UpdateBranch" {
		t.Fatalf("tick 2: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	// Updated on GitHub: new head b2, a clean update of b1. CI reruns.
	b.PR.HeadRefOid, b.BaseAhead, b.CI.State = "b2", false, "pending"
	got = MergeLine([]View{b}, nil, p, t0)
	if describe(got["b"]) != "Wait" {
		t.Fatalf("tick 3: %s", describe(got["b"]))
	}
	b.CI.State = "pass"
	got = MergeLine([]View{b}, nil, p, t0)
	if m, ok := got["b"].(Merge); !ok || m.Head != "b2" || m.Method != "merge" {
		t.Fatalf("tick 4: %#v", got["b"])
	}
}

// The head of the line is updated whenever main has commits it lacks, even
// green and with auto-merge on, on a repo whose rules do not require PRs to
// be up to date: its CI must run against the main it merges into. Once up to
// date, a clean update keeps the review and only CI reruns.
func TestMergeLineHeadBehindMain(t *testing.T) {
	for _, c := range []struct {
		name      string
		head      string // a2 is a clean update of the reviewed a1
		baseAhead bool
		ci        string
		want      string
	}{
		{"green and behind is updated, not merged", "a1", true, "pass", "UpdateBranch"},
		{"pending and behind is updated", "a1", true, "pending", "UpdateBranch"},
		{"green and up to date merges", "a1", false, "pass", "Merge"},
		{"after a clean update CI reruns", "a2", false, "pending", "Wait"},
		{"after a clean update green merges", "a2", false, "pass", "Merge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.AutoMerge = true
			v := line("a", c.head, "a1", t0, true)
			v.BaseAhead, v.CI.State = c.baseAhead, c.ci
			got := MergeLine([]View{v}, nil, p, t0)["a"]
			if describe(got) != c.want {
				t.Fatalf("%s (%+v), want %s", describe(got), got, c.want)
			}
			if u, ok := got.(UpdateBranch); ok {
				if u.Head != c.head {
					t.Errorf("update at %s, want %s", u.Head, c.head)
				}
				if u.Reason != "" {
					t.Errorf("merge line UpdateBranch.Reason = %q, want empty", u.Reason)
				}
			}
		})
	}
}

// Main is red: the head of the line fails the same check, so it waits out of
// the line, and the PR behind it (a fix for main, green) merges.
func TestMergeLineNotHeldByRedMain(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	red := []ghtype.Check{{Typename: "CheckRun", Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}}
	a := line("a", "a1", "a1", t0, true)
	a.CI = ghtype.CI{State: "fail", Failed: red}
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	a.Main, b.Main = ghtype.CI{State: "fail", Failed: red}, ghtype.CI{State: "fail", Failed: red}
	got := MergeLine([]View{a, b}, nil, p, t0)
	if describe(got["a"]) != "Wait" || describe(got["b"]) != "Merge" {
		t.Fatalf("a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
	// Main is green again: a is the PR's own red, triaged at the head.
	a.Main, b.Main = ghtype.CI{State: "pass"}, ghtype.CI{State: "pass"}
	got = MergeLine([]View{a, b}, nil, p, t0)
	if describe(got["a"]) != "Move:stage:changes" || describe(got["b"]) != "Wait" {
		t.Fatalf("green main: a=%s b=%s", describe(got["a"]), describe(got["b"]))
	}
}

// A red PR behind a green main is updated from main before its failures go to
// the author, at stage ci, at stage review, and at the head of the merge line.
func TestRedPRBehindGreenMain(t *testing.T) {
	redCI := ghtype.CI{State: ghtype.CIFail, Failed: []ghtype.Check{{Typename: "CheckRun", Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}}}
	greenMain := ghtype.CI{State: ghtype.CIPass}
	t.Run("Decide", func(t *testing.T) {
		for _, c := range []struct {
			name      string
			stage     string
			baseAhead bool
			want      string
		}{
			{"stage ci behind green main", beadtype.StageCI, true, "UpdateBranch"},
			{"stage review behind green main", beadtype.StageReview, true, "UpdateBranch"},
			{"stage ci up to date", beadtype.StageCI, false, "Move:stage:changes"},
			{"stage review up to date", beadtype.StageReview, false, "Move:stage:changes"},
		} {
			t.Run(c.name, func(t *testing.T) {
				v := View{Bead: bead("b", c.stage), State: st(), PR: pr("h1"), CI: redCI, Main: greenMain, BaseAhead: c.baseAhead}
				got := Decide(v, policy())
				if describe(got) != c.want {
					t.Fatalf("got %s (%+v), want %s", describe(got), got, c.want)
				}
				if u, ok := got.(UpdateBranch); ok {
					if u.Head != "h1" || u.Reason == "" {
						t.Errorf("UpdateBranch = %+v, want head h1 with reason", u)
					}
				}
			})
		}
	})
	t.Run("MergeLine", func(t *testing.T) {
		for _, c := range []struct {
			name      string
			baseAhead bool
			atHead    bool
			want      string
		}{
			{"head of line behind green main", true, true, "UpdateBranch"},
			{"head of line up to date", false, true, "Move:stage:changes"},
			{"behind head of line waits", true, false, "Wait"},
		} {
			t.Run(c.name, func(t *testing.T) {
				p := policy()
				p.AutoMerge = true
				target := line("a", "a1", "a1", t0, true)
				target.CI, target.Main, target.BaseAhead = redCI, greenMain, c.baseAhead
				views := []View{target}
				if c.atHead {
					views = append(views, line("b", "b1", "b1", t0.Add(time.Minute), true))
				} else {
					target.Approval.Since = t0.Add(time.Minute)
					views = []View{line("lead", "l1", "l1", t0, true), target}
				}
				got := MergeLine(views, nil, p, t0)["a"]
				if describe(got) != c.want {
					t.Fatalf("got %s (%+v), want %s", describe(got), got, c.want)
				}
				if u, ok := got.(UpdateBranch); ok {
					if u.Head != "a1" || u.Reason == "" {
						t.Errorf("UpdateBranch = %+v, want head a1 with reason", u)
					}
				}
			})
		}
	})
}

func TestMergeLineChangedDiffGoesBackToReview(t *testing.T) {
	v := line("a", "a2", "a1", t0, false)
	if describe(MergeLine([]View{v}, nil, policy(), t0)["a"]) != "Move:stage:ci" {
		t.Fatal("want CI, then a new review")
	}
}

// New code since the approval wins over a conflict: CI first, as before the
// prelude was shared.
func TestMergeLineChangedDiffBeforeConflict(t *testing.T) {
	v := line("a", "a2", "a1", t0, false)
	v.PR.Mergeable = "CONFLICTING"
	if got := describe(MergeLine([]View{v}, nil, policy(), t0)["a"]); got != "Move:stage:ci" {
		t.Fatalf("got %s, want Move:stage:ci", got)
	}
}

func TestMergeLineConflictGoesToAuthor(t *testing.T) {
	v := line("a", "a1", "a1", t0, true)
	v.PR.Mergeable = "CONFLICTING"
	m, ok := MergeLine([]View{v}, nil, policy(), t0)["a"].(Move)
	if !ok || m.To != beadtype.StageChanges || !strings.HasPrefix(m.Handoff, "update from main") {
		t.Fatalf("%#v", m)
	}
}

// A PR that returns to the line with an earlier place waits while a later
// PR's clean update is in flight, then goes first.
func TestMergeLineUpdatingHeadIsNotOvertaken(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	returning := line("early", "e1", "e1", t0, true)
	updating := line("late", "l2", "l1", t0.Add(time.Hour), true) // l2 is a clean update of l1
	updating.CI.State = "pending"
	got := MergeLine([]View{returning, updating}, nil, p, t0)
	if describe(got["late"]) != "Wait" || !strings.Contains(got["early"].(Wait).Reason, "position 2") {
		t.Fatalf("early=%#v late=%#v", got["early"], got["late"])
	}
	updating.CI.State = "pass"
	got = MergeLine([]View{returning, updating}, nil, p, t0)
	if describe(got["late"]) != "Merge" || describe(got["early"]) != "Wait" {
		t.Fatalf("early=%s late=%s", describe(got["early"]), describe(got["late"]))
	}
}

func TestMergeLineAutoMergeOff(t *testing.T) {
	got := MergeLine([]View{line("a", "a1", "a1", t0, true)}, nil, policy(), t0)
	if describe(got["a"]) != "ReadyToMerge" {
		t.Fatal(describe(got["a"]))
	}
}

func TestMergeLineHeadFailsCI(t *testing.T) {
	a := line("a", "a2", "a1", t0, true)
	a.CI = ghtype.CI{State: "fail", Failed: []ghtype.Check{{Name: "e2e", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/9/job/1"}}}
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	got := MergeLine([]View{a, b}, nil, policy(), t0)
	if m, ok := got["a"].(Move); !ok || m.To != beadtype.StageChanges {
		t.Fatalf("a failed check at the head goes to the author: %#v", got["a"])
	}
	if describe(got["b"]) != "Wait" {
		t.Fatalf("b moves up next tick, once a has left: %s", describe(got["b"]))
	}
}

func TestMergeLineNativeQueue(t *testing.T) {
	for _, c := range []struct {
		name      string
		autoMerge bool
		want      string
	}{
		{"auto-merge on", true, "Enqueue"},
		{"auto-merge off waits for the lead", false, "ReadyToMerge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.MergeQueue = true
			p.AutoMerge = c.autoMerge
			a, b := line("a", "a1", "a1", t0, true), line("b", "b1", "b1", t0.Add(time.Minute), true)
			b.BaseAhead = true
			got := MergeLine([]View{a, b}, nil, p, t0)
			if describe(got["a"]) != c.want || describe(got["b"]) != c.want {
				t.Fatalf("a=%s b=%s, want %s", describe(got["a"]), describe(got["b"]), c.want)
			}
		})
	}
}

func TestStuck(t *testing.T) {
	v := line("a", "a1", "a1", t0, true)
	if len(Stuck([]View{v}, policy(), t0.Add(23*time.Hour))) != 0 || len(Stuck([]View{v}, policy(), t0.Add(25*time.Hour))) != 1 {
		t.Fatal("stuck after 24h")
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

func TestSchedule(t *testing.T) {
	impl := func(id, area string, prio int) Candidate {
		b := bead(id, beadtype.StageImplement, "area:"+area)
		b.Priority = prio
		return Candidate{Bead: b, Start: Start{Mode: "new"}}
	}
	rev := Candidate{Bead: bead("r", beadtype.StageReview, "area:ui"), Start: Start{Mode: "review"}}
	got := Schedule([]Candidate{impl("i1", "ui", 0), impl("i2", "api", 1), impl("i3", "db", 2), rev}, map[string]string{"db": "d1"}, Slots{Global: 3, Repo: 3})
	var ids []string
	for _, c := range got {
		ids = append(ids, c.Bead.ID)
	}
	// review first; i1 shares the review's area; i3's area is busy.
	if strings.Join(ids, ",") != "r,i2" {
		t.Fatalf("got %v", ids)
	}
	if len(Schedule([]Candidate{rev}, nil, Slots{Global: 0, Repo: 3})) != 0 {
		t.Fatal("global cap")
	}
}

// Refinement's beads fill free slots when nothing else waits, and keep one
// run going while the lead's work waits.
func TestScheduleRefined(t *testing.T) {
	cand := func(id string, prio int, labels ...string) Candidate {
		b := bead(id, beadtype.StageImplement, labels...)
		b.Priority = prio
		return Candidate{Bead: b, Start: Start{Mode: "new"}}
	}
	ids := func(cs []Candidate) string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Bead.ID)
		}
		return strings.Join(out, ",")
	}
	r1, r2, r3 := cand("r1", 1, Refined), cand("r2", 1, Refined), cand("r3", 1, Refined)
	lead := cand("lead", 2)
	cases := []struct {
		name  string
		cands []Candidate
		slots Slots
		want  string
	}{
		{"idle: every slot", []Candidate{r1, r2, r3}, Slots{Global: 3, Repo: 3}, "r1,r2,r3"},
		{"the lead waits: one refined", []Candidate{r1, r2, lead}, Slots{Global: 3, Repo: 3}, "r1,lead"},
		{"the lead waits, one refined running: none", []Candidate{r1, lead}, Slots{Global: 3, Repo: 3, Refined: 1}, "lead"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ids(Schedule(c.cands, nil, c.slots)); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestBusyAreas(t *testing.T) {
	mk := func(id, stage, status, area string) beadtype.Bead {
		b := bead(id, stage, "area:"+area)
		b.Status = status
		return *b
	}
	bs := []beadtype.Bead{
		mk("open-ci", beadtype.StageCI, "open", "ci"),
		mk("blocked-review", beadtype.StageReview, "blocked", "lead"),
		mk("held-merge", beadtype.StageMerge, "in_progress", "held"),
		mk("blocked-changes", beadtype.StageChanges, "blocked", "changes"),
		mk("z-two", beadtype.StageCI, "open", "two"),
		mk("a-two", beadtype.StageReview, "blocked", "two"),
		mk("blocked-implement", beadtype.StageImplement, "blocked", "noPR"),
		mk("open-implement", beadtype.StageImplement, "open", "queued"),
		mk("closed-merge", beadtype.StageMerge, "closed", "done"),
		mk("unstaged", "", "blocked", "unplanned"),
		{ID: "no-area", Status: "blocked", Labels: []string{beadtype.StageReview}},
	}
	want := map[string]string{"ci": "open-ci", "lead": "blocked-review", "held": "held-merge", "changes": "blocked-changes", "two": "a-two"}
	got := BusyAreas(bs)
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, c := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"a working run holds its area", beadtype.Bead{ID: "run-impl", Status: "in_progress", Assignee: runrec.RunPrefix + "7", Labels: []string{beadtype.StageImplement, "area:queued"}}, "run-impl"},
		{"held by hand at implement holds nothing", beadtype.Bead{ID: "hand-impl", Status: "in_progress", Assignee: "eric", Labels: []string{beadtype.StageImplement, "area:queued"}}, ""},
		{"a working run keeps the lowest holder", beadtype.Bead{ID: "zz-run", Status: "in_progress", Assignee: runrec.RunPrefix + "7", Labels: []string{beadtype.StageImplement, "area:two"}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := AreaHolders(append(slices.Clone(bs), c.b))
			w := maps.Clone(want)
			if c.want != "" {
				w[c.b.Area()] = c.want
			}
			if !maps.Equal(got, w) {
				t.Errorf("got %v, want %v", got, w)
			}
		})
	}
}

func TestAreaWait(t *testing.T) {
	holders := map[string]string{"ui": "f-held"}
	for _, c := range []struct {
		name string
		b    *beadtype.Bead
		want string
	}{
		{"new work in a held area", bead("f-new", beadtype.StageImplement, "area:ui"), "f-held"},
		{"new work in a free area", bead("f-new", beadtype.StageImplement, "area:api"), ""},
		{"no area", bead("f-new", beadtype.StageImplement), ""},
		{"the holder itself", bead("f-held", beadtype.StageImplement, "area:ui"), ""},
		{"a review keeps its own PR going", bead("f-rev", beadtype.StageReview, "area:ui"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := AreaWait(c.b, holders); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	held := &beadtype.Bead{ID: "b", Status: "in_progress", Assignee: "run-2"}
	crashOnce := hist(rec(t0, "run: run-1", "skill: dispatcher", "mode: crash"))
	if o := Classify("run-2", held, st(), Exit{}); o.Kind != Failed || o.Escalate {
		t.Errorf("first crash: %+v", o)
	}
	if o := Classify("run-2", held, fold(crashOnce...), Exit{TimedOut: true}); o.Kind != Failed || o.Mode != runrec.ModeTimeout || !o.Escalate {
		t.Errorf("second failure: %+v", o)
	}
	if o := Classify("run-2", held, fold(crashOnce...), Exit{Result: agentrun.Result{Err: &agentrun.LimitError{}}}); o.Kind != Interrupted {
		t.Errorf("limit: %+v", o)
	}
	if o := Classify("run-2", held, fold(crashOnce...), Exit{Infra: true}); o.Kind != Interrupted {
		t.Errorf("docker failed to run the agent: %+v", o)
	}
	limitBetween := hist(rec(t0, "run: run-1", "skill: dispatcher", "mode: crash"), rec(t0, "run: run-x", "skill: dispatcher", "mode: interrupted"))
	if o := Classify("run-2", held, fold(limitBetween...), Exit{}); !o.Escalate {
		t.Errorf("an interruption does not reset the failure count: %+v", o)
	}
	answered := hist(crashOnce[0], answer("Try again, the flaky test is fixed."))
	if o := Classify("run-2", held, fold(answered...), Exit{}); o.Escalate {
		t.Errorf("the lead's answer starts a fresh count: %+v", o)
	}
	if o := Classify("run-2", held, st(), Exit{Result: agentrun.Result{Err: agentrun.ErrSessionNotFound}}); o.Kind != ResumeFailed {
		t.Errorf("resume: %+v", o)
	}
	blocked := &beadtype.Bead{ID: "b", Status: "blocked", Labels: []string{beadtype.NeedsHuman, beadtype.StageImplement}}
	if o := Classify("run-2", blocked, st(), Exit{}); o.Kind != Escalated {
		t.Errorf("escalated: %+v", o)
	}
	moved := &beadtype.Bead{ID: "b", Status: "open", Labels: []string{beadtype.StageCI}}
	if o := Classify("run-2", moved, st(), Exit{}); o.Kind != Advanced {
		t.Errorf("advanced: %+v", o)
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
		return "RestartChecks"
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
		{"unpinned record: fallback model, fresh session", author("sonnet", "s-1"), nil, "claude:claude-opus-5-5", "", true},
		{"author's provider paused: another model, fresh session", author("claude:claude-sonnet-5-5", "s-1"), map[string]config.Limit{"claude": {}}, "agy:gemini-4", "", true},
		{"author up, the rest paused: the author", author("claude:claude-sonnet-5-5", "s-1"), map[string]config.Limit{"agy": {}}, "claude:claude-sonnet-5-5", "s-1", true},
		{"everything paused", author("claude:claude-sonnet-5-5", "s-1"), map[string]config.Limit{"claude": {}, "agy": {}}, "", "", false},
		{"author's provider has no backend: fallback model, fresh session", author("codex:gpt-5", "s-1"), nil, "claude:claude-opus-5-5", "", true},
		{"a stopped run resumes before the author", State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}, Stopped: &Stopped{Model: "agy:gemini-4", Session: "s-2"}}, nil, "agy:gemini-4", "s-2", true},
		{"a stopped run's provider paused: the author", State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}, Stopped: &Stopped{Model: "agy:gemini-4", Session: "s-2"}}, map[string]config.Limit{"agy": {}}, "claude:claude-sonnet-5-5", "s-1", true},
		{"a stopped run's provider has no backend: the author", State{Author: &Author{Model: "claude:claude-sonnet-5-5", Session: "s-1"}, Stopped: &Stopped{Model: "codex:gpt-5", Session: "s-2"}}, nil, "claude:claude-sonnet-5-5", "s-1", true},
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

func TestLimited(t *testing.T) {
	limits := map[string]config.Limit{"claude": {Until: t0.Add(time.Hour)}}
	for _, c := range []struct {
		name, provider string
		now            time.Time
		want           bool
	}{
		{"before the reset", "claude", t0, true},
		{"at the reset", "claude", t0.Add(time.Hour), false},
		{"another provider", "codex", t0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Limited(limits, c.provider, c.now); got != c.want {
				t.Errorf("Limited = %v, want %v", got, c.want)
			}
		})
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
		{"provider paused", bead("b", beadtype.StageImplement), State{Stopped: &Stopped{Model: "agy:gemini-4", Session: "s-1"}}, map[string]config.Limit{"agy": {}}, fresh},
		{"unpinned model", bead("b", beadtype.StageImplement), State{Stopped: &Stopped{Model: "sonnet", Session: "s-1"}}, nil, fresh},
		{"provider has no backend", bead("b", beadtype.StageImplement), State{Stopped: &Stopped{Model: "codex:gpt-5", Session: "s-1"}}, nil, fresh},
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
