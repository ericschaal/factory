package contract

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/schema"
)

func TestCheckCovered(t *testing.T) {
	sound := &Goal{ID: "sound-code", Goal: "Keep the code sound: restructure code that fights its model.", Done: "No append-only   workaround is left in internal/."}
	fast := &Goal{ID: "fast-board", Goal: "Make the board fast.", Done: "The board loads in under a second."}
	cases := []struct {
		name    string
		goal    *Goal
		lead    []string
		covered []Covered
		want    string // part of the one error, "" for none
	}{
		{"none claimed", nil, []string{"design"}, nil, ""},
		{"goal's words", sound, nil, []Covered{{Risk: "design", Quote: "restructure code that fights its model"}}, ""},
		{"case, spacing and quotation marks", sound, nil, []Covered{{Risk: "design", Quote: "“Restructure  code that fights its model”"}}, ""},
		{"done line's words", sound, nil, []Covered{{Risk: "design", Quote: "No append-only workaround is left"}}, ""},
		{"another risk waits for the lead", sound, []string{"dependency"}, []Covered{{Risk: "design", Quote: "restructure code"}}, ""},
		{"no goal", nil, nil, []Covered{{Risk: "design", Quote: "restructure code"}}, "serves no goal"},
		{"words not in the goal", fast, nil, []Covered{{Risk: "ci-workflows", Quote: "change the CI workflow"}}, "is not in goal fast-board"},
		{"words of another goal", fast, nil, []Covered{{Risk: "design", Quote: "restructure code that fights its model"}}, "is not in goal fast-board"},
		{"words only around the quote", sound, nil, []Covered{{Risk: "design", Quote: "restructure all code"}}, "is not in goal sound-code"},
		{"one word of the goal", fast, nil, []Covered{{Risk: "design", Quote: "board"}}, "is not in goal fast-board or its done line as two or more whole words"},
		{"blank quote", sound, nil, []Covered{{Risk: "design", Quote: " \"\" "}}, "is not in goal sound-code"},
		{"also for the lead", sound, []string{"design"}, []Covered{{Risk: "design", Quote: "restructure code"}}, "is in risks too"},
		{"twice", sound, nil, []Covered{{Risk: "design", Quote: "restructure code"}, {Risk: "design", Quote: "fights its model"}}, "covered twice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			errs := CheckCovered(c.goal, c.lead, c.covered)
			switch {
			case c.want == "" && len(errs) > 0:
				t.Errorf("errors %q, want none", errs)
			case c.want != "" && (len(errs) != 1 || !strings.Contains(errs[0], c.want)):
				t.Errorf("errors %q, want one with %q", errs, c.want)
			}
		})
	}
}

func TestGoalSays(t *testing.T) {
	g := Goal{ID: "fast-board", Goal: "Make it fast, and add a dependency.", Done: "The board loads in under a second, and the CLI may support --force, then remove ... dependency. Remove a dependency — simplify setup."}
	cases := []struct {
		name  string
		quote string
		want  bool
	}{
		{"exact phrase", "make it fast", true},
		{"phrase before a comma", "it fast", true},
		{"phrase before a period", "add a dependency", true},
		{"part of a word", "ast", false},
		{"phrase ending in part of a word", "make it fas", false},
		{"phrase starting in part of a word", "ake it", false},
		{"one word", "dependency", false},
		{"one letter", "a", false},
		{"done line's phrase", "loads in under", true},
		{"across goal and done line", "dependency the board", false},
		{"quoted, odd case and spacing", "  “Make   IT  fast” ", true},
		{"words inside other punctuation", "support force", false},
		{"words with their own punctuation", "support --force", true},
		{"words apart in the goal", "remove dependency", false},
		{"words with the ellipsis between them", "remove ... dependency", true},
		{"one word and an ellipsis", "remove ...", false},
		{"one word and a dash", "dependency —", false},
		{"words with the dash between them", "remove a dependency — simplify", true},
		{"words not in order", "fast it make", false},
		{"blank", " \"\" ", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := g.Says(c.quote); got != c.want {
				t.Errorf("Says(%q) = %v, want %v", c.quote, got, c.want)
			}
		})
	}
}

// Every agent's schema takes the risk names and what each means from the
// factory's list.
func TestRiskSchemas(t *testing.T) {
	for name, s := range map[string]string{"plan": schema.For[Plan](), "refine": schema.For[Refine](), "review": schema.For[Review]()} {
		t.Run(name, func(t *testing.T) {
			for _, r := range beadtype.Risks {
				if n := strings.Count(s, `"`+r.Name+`"`); n < 2 {
					t.Errorf("%s is allowed in %d places, want risks and covered", r.Name, n)
				}
				if !strings.Contains(s, r.Name+" ("+r.Means+")") {
					t.Errorf("schema does not say what %s means", r.Name)
				}
			}
			if !strings.Contains(s, "Coverage is never inferred") {
				t.Error("schema does not state the rule of cover")
			}
		})
	}
}

func TestPlanCheckCovered(t *testing.T) {
	brief := Brief{Goals: []Goal{{ID: "sound-code", Goal: "Restructure code that fights its model.", Done: "d"}}}
	cases := []struct {
		name string
		bead PlannedBead
		want string
	}{
		{"covered by its goal", PlannedBead{Goal: "sound-code", Covered: CoveredRisks{{Risk: "design", Quote: "restructure code"}}}, ""},
		{"no goal", PlannedBead{Covered: CoveredRisks{{Risk: "design", Quote: "restructure code"}}}, "/beads/0/covered/0: it serves no goal"},
		{"unknown goal", PlannedBead{Goal: "speed"}, "/beads/0/goal"},
		{"not the goal's words", PlannedBead{Goal: "sound-code", Covered: CoveredRisks{{Risk: "dependency", Quote: "upgrade freely"}}}, "/beads/0/covered/0/quote"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Plan{Beads: []PlannedBead{c.bead}}.CheckCovered(brief)
			if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
	b := PlannedBead{Size: "s", Risks: Risks{"dependency"}, Goal: "sound-code", Covered: CoveredRisks{{Risk: "design", Quote: "restructure code"}}}
	want := []string{"size:s", "risk:dependency", "goal:sound-code", "risk:design", "covered:design"}
	if got := b.Labels(); !slices.Equal(got, want) {
		t.Errorf("labels %v, want %v", got, want)
	}
}

// A review's covered risks are ones it found in the diff, under the goal
// its brief names, in that goal's words.
func TestReviewCheckCovered(t *testing.T) {
	sound := &Goal{ID: "sound-code", Goal: "Restructure code that fights its model.", Done: "d"}
	cases := []struct {
		name    string
		goal    *Goal
		risks   Risks
		covered CoveredRisks
		want    string
	}{
		{"covered", sound, Risks{"design"}, CoveredRisks{{Risk: "design", Quote: "restructure code"}}, ""},
		{"not a risk it found", sound, Risks{}, CoveredRisks{{Risk: "design", Quote: "restructure code"}}, "is not in risks"},
		{"no goal", nil, Risks{"design"}, CoveredRisks{{Risk: "design", Quote: "restructure code"}}, "serves no goal"},
		{"not the goal's words", sound, Risks{"ci-workflows"}, CoveredRisks{{Risk: "ci-workflows", Quote: "edit the workflows"}}, "is not in goal sound-code"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := input(1)
			in.Goal = c.goal
			r := merge(in)
			r.Risks, r.Covered = c.risks, c.covered
			err := r.Check(in, func(string) bool { return true })
			if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
}

// The review's brief carries the goal the bead serves, or says none, and
// the review on the PR shows each covered risk with the goal and its words.
func TestReviewBriefGoal(t *testing.T) {
	in := input(1)
	if got := in.Brief(); !strings.Contains(got, "## Product brief goal the bead serves\n\nnone\n") {
		t.Errorf("a bead with no goal:\n%s", got)
	}
	in.Goal = &Goal{ID: "sound-code", Goal: "Restructure code that fights its model.", Done: "No workaround is left."}
	in.Covered = []Covered{{Risk: "design", Goal: "sound-code", Quote: "restructure code"}}
	got := in.Brief()
	for _, want := range []string{"`sound-code`: Restructure code that fights its model. Done when: No workaround is left.", "covered by goal `sound-code`, which says \"restructure code\""} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q:\n%s", want, got)
		}
	}
	rr := ReviewRecord{Verdict: VerdictMerge, Round: 1, Risks: []string{"design"}, Covered: in.Covered}
	if body := rr.Body(in, "m"); !strings.Contains(body, "covered by goal `sound-code`, which says \"restructure code\"") {
		t.Errorf("review body lacks the cover:\n%s", body)
	}
}

func TestRefineCheckCovered(t *testing.T) {
	in := RefineInput{Ready: 1, Backlog: []BacklogBead{{ID: "f-1", Title: "t", Type: "task", Status: "open"}},
		Product: Brief{Goals: []Goal{{ID: "sound-code", Goal: "Restructure code that fights its model.", Done: "d"}, {ID: "fast-board", Goal: "Make the board fast.", Done: "d"}}}}
	spec := func(goal string, risks Risks, covered CoveredRisks) *Respec {
		return &Respec{Title: "t", Description: "d", Criteria: []string{"c"}, Design: "Out of scope: x", Size: "s",
			Rating: Rating{Urgent: "no", Goal: goal}, Risks: risks, Covered: covered}
	}
	cases := []struct {
		name string
		spec *Respec
		want string
	}{
		{"restructure under the sound-code goal", spec("sound-code", Risks{}, CoveredRisks{{Risk: "design", Quote: "Restructure code that fights its model"}}), ""},
		{"a CI change under a goal that does not say so", spec("fast-board", Risks{}, CoveredRisks{{Risk: "ci-workflows", Quote: "make the CI fast"}}), "/moves/0/spec/covered/0/quote"},
		{"no goal", spec("", Risks{}, CoveredRisks{{Risk: "design", Quote: "restructure code"}}), "/moves/0/spec/covered/0: it serves no goal"},
		{"named for the lead too", spec("sound-code", Risks{"design"}, CoveredRisks{{Risk: "design", Quote: "restructure code"}}), "is in risks too"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "r", Spec: c.spec}}}.Check(in)
			if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
	got := spec("sound-code", Risks{"dependency"}, CoveredRisks{{Risk: "design", Quote: "q"}}).RiskLabels()
	if want := []string{"risk:dependency", "risk:design", "covered:design"}; !slices.Equal(got, want) {
		t.Errorf("labels %v, want %v", got, want)
	}
}
