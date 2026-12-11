package contract

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/schema"
)

func TestRefineSchema(t *testing.T) {
	if s := schema.For[Refine](); !strings.Contains(s, `"moves"`) || !strings.Contains(s, `"ideas"`) || !strings.Contains(s, `"risks"`) {
		t.Fatalf("schema: %s", s)
	}
	bad := []byte(`{"moves":[{"id":"f-1","action":"update","reason":"r","spec":{"title":"t","description":"d","criteria":[],"design":"","size":"s","advanced":false,"priority":2,"risks":["bogus"]}}],"ideas":[],"notes":""}`)
	if _, err := schema.Decode[Refine](bad); err == nil || !strings.Contains(err.Error(), "ci-workflows") {
		t.Errorf("unknown risk decoded as %v, want enum error", err)
	}
	for name, rating := range map[string]string{
		"no urgent":            `"goal":""`,
		"an old severity":      `"severity":"none","goal":""`,
		"urgent not yes or no": `"urgent":"maybe","goal":""`,
	} {
		t.Run(name, func(t *testing.T) {
			raw := []byte(`{"moves":[{"id":"f-1","action":"rate","reason":"r","rating":{` + rating + `}}],"ideas":[],"notes":""}`)
			if _, err := schema.Decode[Refine](raw); err == nil {
				t.Errorf("a rating with %s decoded", name)
			}
		})
	}
	ok := []byte(`{"moves":[{"id":"f-1","action":"rate","reason":"r","rating":{"urgent":"no","goal":""}}],"ideas":[],"notes":""}`)
	if _, err := schema.Decode[Refine](ok); err != nil {
		t.Errorf("a rating with urgent: %v", err)
	}
}

func TestRespecRiskLabels(t *testing.T) {
	for _, c := range []struct {
		name  string
		risks []string
		want  []string
	}{
		{"none", nil, nil},
		{"ci-workflows", []string{"ci-workflows"}, []string{beadtype.AllowWorkflows}},
		{"another risk", []string{"security"}, []string{"risk:security"}},
		{"multiple deduplicated", []string{"ci-workflows", "stored-data", "ci-workflows"}, []string{beadtype.AllowWorkflows, "risk:stored-data"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := (Respec{Risks: c.risks}).RiskLabels(); !slices.Equal(got, c.want) {
				t.Errorf("RiskLabels(%v) = %v, want %v", c.risks, got, c.want)
			}
		})
	}
}

func TestRefineCheck(t *testing.T) {
	in := RefineInput{
		Product: Brief{Purpose: "A CLI."},
		Backlog: []BacklogBead{
			{ID: "f-1", Title: "Follow-up", Type: "task", Status: "deferred", Own: true, Closable: true},
			{ID: "b-1", Title: "A bug", Type: "bug", Status: "open", Own: true, Closable: true},
			{ID: "f-2", Title: "Other follow-up", Type: "task", Status: "open", Own: true},
			{ID: "h-1", Title: "Lead's idea", Type: "task", Status: "open"},
			{ID: "r-1", Title: "Edits CI", Type: "task", Status: "open", Own: true, Labels: []string{beadtype.AllowWorkflows}},
		},
		InFlight: []InFlightBead{{ID: "q-1", Title: "Being built"}},
		Titles:   []string{"taken", "dropped earlier"},
		Ready:    1,
		Approval: 1,
		Plan:     1,
	}
	spec := func(edit ...func(*Respec)) *Respec {
		s := &Respec{Title: "Do it", Description: "why", Criteria: []string{"a test shows it"}, Design: "x.go. Out of scope: y.", Size: "s", Rating: Rating{Urgent: "no"}}
		for _, e := range edit {
			e(s)
		}
		return s
	}
	inFlight, idle := in, in
	inFlight.Ready, idle.Ready = 0, 2
	inFlight.Plan, idle.Plan = 0, 2
	risky := spec(func(s *Respec) { s.Risks = Risks{"security"} })
	waiting := Move{ID: "r-1", Action: "ready", Reason: "x", Spec: risky}
	queueing := Move{ID: "f-1", Action: "ready", Reason: "x", Spec: spec()}
	secondWaiting := Move{ID: "f-2", Action: "ready", Reason: "x", Spec: risky}
	noApproval := in
	noApproval.Approval = 0
	cases := []struct {
		name string
		in   RefineInput
		r    Refine
		want string
	}{
		{"ready, close, defer, idea", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "next", Spec: spec()},
			{ID: "b-1", Action: "close", Reason: "fixed already"}, {ID: "h-1", Action: "defer", Reason: "later"}},
			Ideas: []Idea{{Title: "Drop dead helper", Type: "chore", Description: "prune", Rating: Rating{Urgent: "no"}}}}, ""},
		{"update keeps it waiting", in, Refine{Moves: []Move{{ID: "f-2", Action: "update", Reason: "sharper", Spec: spec(func(s *Respec) { s.Criteria, s.Design = nil, "" })}}}, ""},
		{"update the lead's bead: allowed", in, Refine{Moves: []Move{{ID: "h-1", Action: "update", Reason: "x", Spec: spec()}}}, ""},
		{"plan the lead's bead", in, Refine{Moves: []Move{{ID: "h-1", Action: "plan", Reason: "next"}}}, ""},
		{"plan with a spec", in, Refine{Moves: []Move{{ID: "h-1", Action: "plan", Reason: "next", Spec: spec()}}}, "only then"},
		{"plan past the cap", in, Refine{Moves: []Move{{ID: "h-1", Action: "plan", Reason: "x"}, {ID: "f-2", Action: "plan", Reason: "x"}}}, "at most 1 bead(s) to the planner"},
		{"plan with no slot", inFlight, Refine{Moves: []Move{{ID: "h-1", Action: "plan", Reason: "x"}}}, "at most 0 bead(s) to the planner"},
		{"not in backlog", in, Refine{Moves: []Move{{ID: "q-9", Action: "defer", Reason: "x"}}}, "not in the backlog"},
		{"close an in-flight bead", in, Refine{Moves: []Move{{ID: "q-1", Action: "close", Reason: "x"}}}, "not in the backlog"},
		{"two moves", in, Refine{Moves: []Move{{ID: "h-1", Action: "defer", Reason: "x"}, {ID: "h-1", Action: "update", Reason: "x", Spec: spec()}}}, "more than one move"},
		{"both limits can be filled", in, Refine{Moves: []Move{waiting, queueing}}, ""},
		{"approval room with a full queue", inFlight, Refine{Moves: []Move{waiting}}, ""},
		{"third waiting bead rejected when approval room is zero", noApproval, Refine{Moves: []Move{queueing, waiting}}, "at most 0 bead(s) ready that need the lead's approval"},
		{"two ready for approval with one slot", in, Refine{Moves: []Move{waiting, secondWaiting}}, "at most 1 bead(s) ready that need the lead's approval"},
		{"two ready", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec()}, {ID: "f-2", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Title = "Other" })}}}, "at most 1 bead(s) ready"},
		{"two ready with two slots", idle, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec()}, {ID: "f-2", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Title = "Other" })}}}, ""},
		{"ready with no slot", inFlight, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec()}}}, "at most 0 bead(s) ready"},
		{"ready without criteria", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Criteria = nil })}}}, "needs acceptance criteria"},
		{"ready without out of scope", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Design = "x.go" })}}}, "out of scope"},
		{"advanced", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Advanced, s.Design = true, "x.go.\nAdvanced: races.\nOut of scope: y." })}}}, ""},
		{"advanced without a reason", in, Refine{Moves: []Move{{ID: "f-1", Action: "update", Reason: "x", Spec: spec(func(s *Respec) { s.Advanced = true })}}}, "starting 'Advanced:'"},
		{"ready the lead's bead: allowed", in, Refine{Moves: []Move{{ID: "h-1", Action: "ready", Reason: "x", Spec: spec()}}}, ""},
		{"ready a size m bead: allowed", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Size = "m" })}}}, ""},
		{"ready with a risk: the lead's yes waits", in, Refine{Moves: []Move{{ID: "r-1", Action: "ready", Reason: "x", Spec: spec()}}}, ""},
		{"ready naming ci-workflows risk: allowed", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Risks = []string{"ci-workflows"} })}}}, ""},
		{"ready naming another risk: allowed", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x", Spec: spec(func(s *Respec) { s.Risks = []string{"security"} })}}}, ""},
		{"update with a risk", in, Refine{Moves: []Move{{ID: "r-1", Action: "update", Reason: "x", Spec: spec()}}}, ""},
		{"update naming ci-workflows risk", in, Refine{Moves: []Move{{ID: "f-1", Action: "update", Reason: "x", Spec: spec(func(s *Respec) { s.Risks = []string{"ci-workflows"} })}}}, ""},
		{"update naming another risk", in, Refine{Moves: []Move{{ID: "f-1", Action: "update", Reason: "x", Spec: spec(func(s *Respec) { s.Risks = []string{"stored-data"} })}}}, ""},
		{"ready without spec", in, Refine{Moves: []Move{{ID: "f-1", Action: "ready", Reason: "x"}}}, "give a spec"},
		{"close with spec", in, Refine{Moves: []Move{{ID: "b-1", Action: "close", Reason: "x", Spec: spec()}}}, "give a spec"},
		{"close the lead's bead", in, Refine{Moves: []Move{{ID: "h-1", Action: "close", Reason: "x"}}}, "not closable"},
		{"defer a deferred bead", in, Refine{Moves: []Move{{ID: "f-1", Action: "defer", Reason: "x"}}}, "already deferred"},
		{"bug loses its steps", in, Refine{Moves: []Move{{ID: "b-1", Action: "update", Reason: "x", Spec: spec()}}}, "Steps to Reproduce"},
		{"renamed onto a taken title", in, Refine{Moves: []Move{{ID: "h-1", Action: "update", Reason: "x", Spec: spec(func(s *Respec) { s.Title = "Taken" })}}}, "already called"},
		{"idea already dropped", in, Refine{Ideas: []Idea{{Title: "Dropped earlier", Type: "task", Description: "d", Rating: Rating{Urgent: "no"}}}}, "already exists"},
		{"an idea with no brief", func() RefineInput { i := in; i.Product = Brief{}; return i }(),
			Refine{Ideas: []Idea{{Title: "A", Type: "task", Description: "d", Rating: Rating{Urgent: "no"}}}}, "no product brief"},
		{"a goal not in the brief", in, Refine{Moves: []Move{{ID: "f-1", Action: "update", Reason: "x", Spec: spec(func(s *Respec) { s.Goal = "nope" })}}}, "not a goal"},
		{"a goal of the brief", func() RefineInput { i := in; i.Product.Goals = []Goal{{ID: "export", Goal: "g", Done: "d"}}; return i }(),
			Refine{Moves: []Move{{ID: "f-1", Action: "update", Reason: "x", Spec: spec(func(s *Respec) { s.Goal = "export" })}}}, ""},
		{"rate an in-flight bead", func() RefineInput { i := in; i.InFlight = []InFlightBead{{ID: "q-1"}}; return i }(),
			Refine{Moves: []Move{{ID: "q-1", Action: "rate", Reason: "x", Rating: &Rating{Urgent: "no"}}}}, ""},
		{"update an in-flight bead", func() RefineInput { i := in; i.InFlight = []InFlightBead{{ID: "q-1"}}; return i }(),
			Refine{Moves: []Move{{ID: "q-1", Action: "update", Reason: "x", Spec: spec()}}}, "not in the backlog"},
		{"rate with no rating", in, Refine{Moves: []Move{{ID: "f-1", Action: "rate", Reason: "x"}}}, "give a rating with rate"},
		{"an idea's goal not in the brief", in, Refine{Ideas: []Idea{{Title: "New", Type: "task", Description: "d", Rating: Rating{Urgent: "no", Goal: "nope"}}}}, "not a goal"},
		{"too many ideas", in, Refine{Ideas: []Idea{{Title: "A", Type: "task", Description: "d", Rating: Rating{Urgent: "no"}},
			{Title: "B", Type: "task", Description: "d", Rating: Rating{Urgent: "no"}}, {Title: "C", Type: "task", Description: "d", Rating: Rating{Urgent: "no"}}}}, "at most 2 ideas"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.r.Check(c.in)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestRefineWritePaths(t *testing.T) {
	in := RefineInput{Backlog: []BacklogBead{{ID: "b-1", Status: beadtype.StatusOpen}}}
	for _, c := range []struct {
		path  string
		valid bool
	}{
		{path: "internal/pipeline/schedule.go", valid: true},
		{path: "docs/Getting Started.md", valid: true},
		{path: "../elsewhere.go"},
		{path: "/absolute.go"},
		{path: "internal/*.go"},
		{path: "docs/one\ntwo"},
	} {
		spec := &Respec{Title: "Write paths", Description: "An update", Size: "s", WritePaths: []string{c.path}}
		out := Refine{Moves: []Move{{ID: "b-1", Action: "update", Reason: "Scope", Spec: spec}}}
		err := out.Check(in)
		if c.valid && err != nil || !c.valid && (err == nil || !strings.Contains(err.Error(), "/spec/write_paths/0")) {
			t.Errorf("path %q, valid %v, check returned %v", c.path, c.valid, err)
		}
	}
}

func TestRefineBriefInFlight(t *testing.T) {
	in := RefineInput{Product: Brief{Purpose: "c"}, Ready: 1,
		Backlog:  []BacklogBead{{ID: "f-1", Title: "Fix the flaky kill test", Type: "bug", Status: "open", Own: true, Closable: true}},
		InFlight: []InFlightBead{{ID: "q-1", Title: "Make the kill test stable"}, {ID: "q-2", Title: "Unblock deploys", Urgent: "yes", Goal: "ship"}, {ID: "q-3", Title: "Tidy", Urgent: "no"}},
	}
	brief := in.Brief()
	backlog, inFlight := strings.Index(brief, "## Backlog"), strings.Index(brief, "## Queued or being built")
	if backlog < 0 || inFlight < backlog {
		t.Fatalf("no in-flight section after the backlog:\n%s", brief)
	}
	if !strings.Contains(brief[inFlight:], "- q-1 — Make the kill test stable") || strings.Contains(brief[:inFlight], "q-1") {
		t.Errorf("q-1 not listed in its own section only:\n%s", brief)
	}
	for _, want := range []string{"- q-1 — Make the kill test stable (not rated)", "- q-2 — Unblock deploys (urgent yes, goal ship)", "- q-3 — Tidy (urgent no, goal none)"} {
		if !strings.Contains(brief[inFlight:], want) {
			t.Errorf("no %q in:\n%s", want, brief[inFlight:])
		}
	}
	if !strings.Contains(brief[inFlight:], "may only rate") || strings.Contains(brief[inFlight:], "f-1") {
		t.Errorf("in-flight section:\n%s", brief[inFlight:])
	}
	if in.InFlight = nil; strings.Contains(in.Brief(), "## Queued") {
		t.Error("an empty in-flight section was rendered")
	}
}
