package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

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
		{name: "another effort is still the author", list: []string{a + "@high", b}, avoid: []string{a + "@low"}, want: b, wantOK: true},
		{name: "other provider with the same model id", list: []string{a, "agy:a"}, avoid: []string{a}, want: "agy:a", wantOK: true},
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
			got, ok := PickModel(tc.list, tc.paused, ModelHistory{LastStart: tc.lastStart, Authors: tc.avoid})
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("PickModel = %q, %v; want %q, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestImplementModel(t *testing.T) {
	p := policy()
	p.Models.Implement, p.Models.ImplementAdvanced = config.ModelList{"claude:claude-sonnet-5-5"}, config.ModelList{"claude:claude-opus-5-5"}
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
		{"label on a paused provider", View{Bead: bead("b", beadtype.StageImplement, "model:claude:claude-fable-5-2"), Paused: map[string]config.Limit{"claude": {}}}, "", false},
		{"list paused", View{Bead: bead("b", beadtype.StageImplement), Paused: map[string]config.Limit{"claude": {}}}, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var want Action = Wait{Reason: allPaused}
			if c.wantOK {
				want = Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: c.want}
			}
			if got := Decide(c.v, p); got != want {
				t.Errorf("Decide = %+v, want %+v", got, want)
			}
		})
	}
}

func TestStoppedModel(t *testing.T) {
	const model = "claude:a"
	stopped := &Stopped{Model: "  claude:a\t", Session: "s-1"}
	noSession := &Stopped{Model: "  claude:a\t"}
	for _, tc := range []struct {
		name         string
		newWorkspace bool
		stopped      *Stopped
		session      string
		want         string
	}{
		{"fresh session", false, stopped, "", model},
		{"different resumed session", false, stopped, "s-2", model},
		{"both session IDs empty", false, noSession, "", model},
		{"only stopped session ID empty", false, noSession, "s-2", model},
		{"new workspace", true, stopped, "", ""},
		{"resuming stopped session", false, stopped, "s-1", ""},
		{"no stopped run", false, nil, "", ""},
		{"empty model", false, &Stopped{Session: "s-1"}, "", ""},
		{"whitespace model", false, &Stopped{Model: " \t\n"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StoppedModel(tc.newWorkspace, tc.stopped, tc.session); got != tc.want {
				t.Errorf("StoppedModel = %q, want %q", got, tc.want)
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
		{"no review models: the default", nil, hist(author), nil, config.DefaultModels().Review.First()},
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

func TestDecideAfterModelFailure(t *testing.T) {
	t.Parallel()
	const author, reviewer, spare = "claude:a", "agy:r", "claude:b"
	for _, tc := range []struct {
		name   string
		stage  string
		failed string
		models config.ModelList
		pin    string
		paused map[string]config.Limit
		want   string
	}{
		{
			name:  "unrelated starts cannot send the retry back to the failed model",
			stage: beadtype.StageImplement, failed: author, models: config.ModelList{author, spare}, want: spare,
		},
		{
			name:  "changes leave the failed author session",
			stage: beadtype.StageChanges, failed: author, models: config.ModelList{author, spare}, want: spare,
		},
		{
			name:  "pinned changes retry fresh on the pin",
			stage: beadtype.StageChanges, failed: author, models: config.ModelList{author, spare}, pin: author, want: author,
		},
		{
			name:  "review prefers another independent model",
			stage: beadtype.StageReview, failed: reviewer + "@high", models: config.ModelList{author, reviewer, spare}, want: spare,
		},
		{
			name:  "author can review fresh after the independent reviewer failed",
			stage: beadtype.StageReview, failed: reviewer, models: config.ModelList{author, reviewer}, want: author,
		},
		{
			name:  "failed model is still available when alone",
			stage: beadtype.StageReview, failed: reviewer, models: config.ModelList{author, reviewer},
			paused: map[string]config.Limit{"claude": {}}, want: reviewer,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := policy()
			p.Models.Implement, p.Models.Review = tc.models, tc.models
			b := bead("b", tc.stage)
			if tc.pin != "" {
				b.Labels = append(b.Labels, "model:"+tc.pin)
			}
			s := State{Author: &Author{Model: author, Session: "old"}}
			s = Step(s, ev(1, runrec.Doc{Mode: runrec.ModeCrash, Model: tc.failed}))
			v := View{Bead: b, State: s, Paused: tc.paused, LastStart: map[string]time.Time{spare: t0}}
			if tc.stage == beadtype.StageReview {
				v.PR = pr("a")
			}
			got, ok := Decide(v, p).(Start)
			if !ok || got.Model != tc.want || got.Session != "" {
				t.Errorf("Decide = %+v, want a fresh start on %q", got, tc.want)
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
			{"unknown provider", "model:ollama:llama-5", "", `provider "ollama" has no agent backend`},
			{"empty model id", "model:claude:", "", "names no model id"},
			{"unsupported effort", "model:claude:opus@none", "", "claude takes the efforts"},
			{"empty effort", "model:agy:gemini-4@", "", "agy takes the efforts"},
			{"provider effort", "model:agy:gemini-4@none", "agy:gemini-4@none", ""},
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

func TestPlanModel(t *testing.T) {
	live := map[string]bool{"claude": true, "agy": false, "codex": true}
	list := config.ModelList{"claude:a@high", "agy:g", "claude:b", "claude:c@max", "unknown:m"}
	reset := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	limits := map[string]config.Limit{
		"claude:daily":  {Model: "claude:a", Until: reset.Add(-time.Hour)},
		"claude:weekly": {Model: "claude:a@low", Until: reset},
	}
	const alternatives = "factory plan --model claude:b\n  factory plan --model claude:c@max"
	for _, tc := range []struct {
		name          string
		list          config.ModelList
		override      *string
		paused        map[string]config.Limit
		want, refusal string
	}{
		{"first", list, nil, nil, "claude:a@high", ""},
		{"listed", list, new("claude:b"), limits, "claude:b", ""},
		{"unlisted", list, new("claude:d@low"), limits, "claude:d@low", ""},
		{"default at two limits", list, nil, limits, "", "claude:a@high is at the claude:weekly usage limit until 2026-12-31T12:00:00Z. Try:\n  " + alternatives},
		{"override at limit", list[1:], new("claude:a"), limits, "", "claude:a is at the claude:weekly usage limit until 2026-12-31T12:00:00Z. Try:\n  " + alternatives},
		{"none available", list, nil, map[string]config.Limit{"claude": {Until: reset}}, "", "claude usage limit until 2026-12-31T12:00:00Z. No model in models.plan"},
		{"headless default", list[1:], nil, nil, "", "agy has no interactive session for agy:g. Try:\n  " + alternatives},
		{"headless default at limit", list[1:], nil, map[string]config.Limit{"agy": {Until: reset}}, "",
			"agy has no interactive session for agy:g. agy:g is at the agy usage limit until 2026-12-31T12:00:00Z. Try:\n  " + alternatives},
		{"quoted alternative", config.ModelList{"agy:g", "claude:a b"}, nil, nil, "", "factory plan --model 'claude:a b'"},
		{"headless override", list, new("agy:m"), nil, "", "agy has no interactive session"},
		{"codex override", list, new("codex:m@high"), limits, "codex:m@high", ""},
		{"codex alternative", config.ModelList{"claude:a", "codex:m"}, nil, limits, "", "Try:\n  factory plan --model codex:m"},
		{"unknown provider", list, new("unknown:m"), nil, "", "unknown provider \"unknown\""},
		{"empty override", list, new(""), nil, "", "<provider>:<model id>"},
		{"missing provider", list, new("opus"), nil, "", "<provider>:<model id>"},
		{"missing model", list, new("claude:@high"), nil, "", "<provider>:<model id>"},
		{"invalid effort", list, new("claude:a@huge"), nil, "", "claude takes the efforts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PlanModel(tc.list, tc.override, tc.paused, live)
			if got != tc.want || (err == nil) != (tc.refusal == "") || (err != nil && !strings.Contains(err.Error(), tc.refusal)) {
				t.Errorf("PlanModel = %q, %v, want %q and refusal containing %q", got, err, tc.want, tc.refusal)
			}
		})
	}
}
