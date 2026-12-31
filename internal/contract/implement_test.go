package contract

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/schema"
)

func implementInput(mode string) ImplementInput {
	in := ImplementInput{Mode: mode, Base: "main", Start: "s0", Test: "go test ./...",
		Bead:     Bead{ID: "b-1", Title: "Do it"},
		Criteria: []Criterion{{1, "a"}, {2, "b"}}}
	if mode == "changes" {
		in.PR = &PR{Number: 7, Head: "s0"}
		in.Items = []Item{{N: 4, Change: Change{Kind: "bug", Problem: "p", Fix: "f"}}}
	}
	return in
}

func done(in ImplementInput, head string) Implement {
	r := Implement{Outcome: Outcome{Kind: "done"}, Title: "feat: b-1", Summary: "did it", Tested: head}
	for _, c := range in.Criteria {
		r.Criteria = append(r.Criteria, Evidence{N: c.N, Evidence: "TestA"})
	}
	for _, it := range in.Items {
		r.Answers = append(r.Answers, EarlierCheck{N: it.N, Fixed: true, Note: "fixed"})
	}
	return r
}

func TestImplementCheck(t *testing.T) {
	moved := Worktree{Head: "h1", Clean: true, Ahead: 2}
	q := &Question{Ask: "?", Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "b", Consequence: "y"}}, Pick: "A", Why: "w"}
	cases := []struct {
		name string
		mode string
		wt   Worktree
		edit func(*ImplementInput, *Implement)
		want string
	}{
		{"new done", "new", moved, func(*ImplementInput, *Implement) {}, ""},
		{"changes done", "changes", moved, func(*ImplementInput, *Implement) {}, ""},
		{"dirty", "new", Worktree{Head: "h1", Ahead: 1}, func(*ImplementInput, *Implement) {}, "uncommitted changes"},
		{"nothing on the branch", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) { r.Tested = "s0" }, "no commits beyond main"},
		{"review items already met, no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(_ *ImplementInput, r *Implement) { r.Tested = "s0" }, ""},
		{"CI failure with no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "s0"
			in.Failed = []CIFailed{{Check: "test"}}
		}, "nothing was committed since s0"},
		{"CI fix an earlier round committed, not yet on the PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "s0"
			in.Failed = []CIFailed{{Check: "test"}}
			in.PR.Head = "p0"
		}, ""},
		{"reset to the PR head", "changes", Worktree{Head: "p0", Clean: true, Ahead: 2}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}}
			in.PR.Head = "p0"
		}, "nothing was committed since p0"},
		{"no PR, no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 3}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "s0"
			in.PR = nil
		}, "nothing was committed since s0"},
		{"no PR, new commit", "changes", moved, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.PR = nil
		}, ""},
		{"tested elsewhere", "new", moved, func(_ *ImplementInput, r *Implement) { r.Tested = "old" }, `"old" is not the head h1`},
		{"no title for a new PR", "new", moved, func(_ *ImplementInput, r *Implement) { r.Title = " " }, "give its title"},
		{"criterion missing", "new", moved, func(_ *ImplementInput, r *Implement) { r.Criteria = r.Criteria[1:] }, "criterion 1 is not answered"},
		{"item missing", "changes", moved, func(_ *ImplementInput, r *Implement) { r.Answers = nil }, "review item 4 is not answered"},
		{"derive when none", "new", moved, func(in *ImplementInput, r *Implement) { in.Criteria, r.Criteria = nil, nil }, "derive them"},
		{"derived", "new", moved, func(in *ImplementInput, r *Implement) {
			in.Criteria, r.Criteria = nil, nil
			r.Derived = []Derived{{"x works", "TestX"}}
		}, ""},
		{"derived beside criteria", "new", moved, func(_ *ImplementInput, r *Implement) { r.Derived = []Derived{{"x", "y"}} }, "leave derived empty"},
		{"flaky", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "red on main"}}}
		}, ""},
		{"flaky: fails the same on the base branch, no new commit", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"},
				Evidence: "TestLogin fails the same way on the untouched base branch; b-7 owns it"}}}
		}, ""},
		{"flaky on the base, a check it did not name", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed = []CIFailed{{Check: "test"}, {Check: "lint"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, OnBase: []string{"lint"}, Evidence: "e"}}}
		}, `/flaky/on_base/0: "lint" is not in checks`},
		{"done, failing only as the base branch does", "new", moved, func(_ *ImplementInput, r *Implement) {
			r.Outcome.BaseFails = "TestLogin fails the same on main at s0; b-7 owns it"
		}, ""},
		{"done, failing as the base does, tested elsewhere", "new", moved, func(_ *ImplementInput, r *Implement) {
			r.Tested, r.Outcome.BaseFails = "s0", "TestLogin fails the same on main"
		}, `"s0" is not the head h1`},
		{"flaky without a failure", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "e"}}}
		}, "no check failed"},
		{"flaky names a passing check", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"lint"}, Evidence: "e"}}}
		}, `"lint" did not fail`},
		{"flaky with changes made", "changes", moved, func(in *ImplementInput, r *Implement) {
			in.Failed = []CIFailed{{Check: "test"}}
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "e"}}}
		}, "the worktree moved"},
		{"flaky after the base was merged in", "changes", Worktree{Head: "m1", Clean: true, Ahead: 2}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers = nil, nil
			in.Failed, in.Merge = []CIFailed{{Check: "test"}}, "clean"
			*r = Implement{Outcome: Outcome{Kind: "flaky", Flaky: &Flaky{Checks: []string{"test"}, Evidence: "e"}}}
		}, "return done to push the merge"},
		{"CI failure, done with only the base merged in", "changes", Worktree{Head: "m1", Clean: true, Ahead: 2}, func(in *ImplementInput, r *Implement) {
			in.Items, r.Answers, r.Tested = nil, nil, "m1"
			in.Failed, in.Merge = []CIFailed{{Check: "test"}}, "clean"
		}, ""},
		{"escalate", "new", Worktree{Head: "s0", Clean: false}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: q}}
		}, ""},
		{"escalate with the work done and tested", "new", moved, func(in *ImplementInput, r *Implement) {
			// A model that finished the bead once picked escalate and filled
			// the question with one word throughout.
			*r = done(*in, "h1")
			r.Outcome = Outcome{Kind: "escalate", Question: &Question{Proposal: "Placeholder", Ask: "Placeholder",
				Options: []Option{{Choice: "Placeholder", Consequence: "Placeholder"}, {Choice: "Placeholder", Consequence: "Placeholder"}},
				Pick:    "A", Why: "Placeholder"}}
		}, "tested is for done only"},
		{"escalate with then close", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: &Question{Ask: "?",
				Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "Close it", Consequence: "nothing to build", Then: ThenClose}},
				Pick:    "B", Why: "already on main"}}}
		}, ""},
		{"escalate with two then close", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: &Question{Ask: "?",
				Options: []Option{{Choice: "a", Consequence: "x", Then: ThenClose}, {Choice: "b", Consequence: "y", Then: ThenClose}},
				Pick:    "A", Why: "w"}}}
		}, "another option already does close"},
		{"escalate with then park", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: "escalate", Question: &Question{Ask: "?",
				Options: []Option{{Choice: "a", Consequence: "x"}, {Choice: "Park it", Consequence: "later", Then: ThenPark}},
				Pick:    "A", Why: "w"}}}
		}, "only the planner's questions park a bead"},
		{"hand-up", "changes", Worktree{Head: "s1", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.HandUp = true
			*r = Implement{Outcome: Outcome{Kind: OutcomeAdvanced, Advanced: "the lock order spans three packages"}}
		}, ""},
		{"hand-up not allowed", "new", moved, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAdvanced, Advanced: "hard"}}
		}, "does not allow a hand-up"},
		{"hand-up with uncommitted work", "new", Worktree{Head: "s0", Clean: false}, func(in *ImplementInput, r *Implement) {
			in.HandUp = true
			*r = Implement{Outcome: Outcome{Kind: OutcomeAdvanced, Advanced: "hard"}}
		}, "commit or discard"},
		{"reshape", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeReshape, Reshape: "store/sqlite.go was replaced by store/jsonfile.go"}}
		}, ""},
		{"reshape with open PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeReshape, Reshape: "stale"}}
		}, "PR #7 is open"},
		{"already-done with commit", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAlreadyDone, AlreadyDone: "commit 0de3360 already adds --limit"}}
		}, ""},
		{"already-done with file and line", "new", Worktree{Head: "s0", Clean: true}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAlreadyDone, AlreadyDone: "cli/flags.go:12 already parses --limit"}}
		}, ""},
		{"already-done with open PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(_ *ImplementInput, r *Implement) {
			*r = Implement{Outcome: Outcome{Kind: OutcomeAlreadyDone, AlreadyDone: "cli/flags.go:12"}}
		}, "PR #7 is open"},
		{"bug done with reproduction", "new", moved, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "bug"
			r.Reproduced = "TestLimit fails on main (got 20 rows, want 5) and passes at the head"
		}, ""},
		{"bug done without reproduction", "new", moved, func(in *ImplementInput, _ *Implement) { in.Bead.Type = "bug" }, "/reproduced: this bead is a bug"},
		{"bug done in changes mode without reproduction", "changes", moved, func(in *ImplementInput, _ *Implement) { in.Bead.Type = "bug" }, "/reproduced: this bead is a bug"},
		{"task done without reproduction", "new", moved, func(in *ImplementInput, _ *Implement) { in.Bead.Type = "task" }, ""},
		{"cannot-reproduce on a bug", "new", Worktree{Head: "s0", Clean: true}, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "bug"
			*r = Implement{Outcome: Outcome{Kind: OutcomeCannotReproduce, CannotReproduce: "followed the steps on main at s0; the list paginates"}}
		}, ""},
		{"cannot-reproduce on a task", "new", Worktree{Head: "s0", Clean: true}, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "task"
			*r = Implement{Outcome: Outcome{Kind: OutcomeCannotReproduce, CannotReproduce: "tried"}}
		}, "only for a bead of type bug"},
		{"cannot-reproduce with open PR", "changes", Worktree{Head: "s0", Clean: true, Ahead: 1}, func(in *ImplementInput, r *Implement) {
			in.Bead.Type = "bug"
			*r = Implement{Outcome: Outcome{Kind: OutcomeCannotReproduce, CannotReproduce: "tried"}}
		}, "PR #7 is open"},
		{"duplicate discovered", "new", moved, func(_ *ImplementInput, r *Implement) {
			r.Discovered = []BeadSpec{{Title: "Fix X"}, {Title: "fix x"}}
		}, "listed twice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := implementInput(c.mode)
			r := done(in, c.wt.Head)
			c.edit(&in, &r)
			err := r.Check(in, c.wt)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestImplementDiscoveredCommitSchema(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		ok          bool
	}{
		{"left out", ``, true},
		{"empty", `,"commit":""`, true},
		{"short sha", `,"commit":"abcdef1"`, true},
		{"40 characters", `,"commit":"0123456789abcdef0123456789abcdef01234567"`, true},
		{"64 characters", `,"commit":"` + strings.Repeat("0123456789abcdef", 4) + `"`, true},
		{"too short", `,"commit":"abcdef"`, false},
		{"too long", `,"commit":"` + strings.Repeat("a", 65) + `"`, false},
		{"non-hex", `,"commit":"abcdefg"`, false},
		{"uppercase", `,"commit":"ABCDEF1"`, false},
		{"not a sha", `,"commit":"HEAD~1"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := `{"title":"T","type":"bug","priority":2,"description":"D","criteria":[],"design":""` + tc.field + `}`
			raw := `{"outcome":{"kind":"done"},"title":"","summary":"","criteria":[],"derived":[],
				"choices":[],"answers":[],"tested":"","discovered":[` + spec + `],"notes":""}`
			if _, err := schema.Decode[Implement]([]byte(raw)); (err == nil) != tc.ok {
				t.Errorf("Implement: err %v, want ok %v", err, tc.ok)
			}
		})
	}
}

func TestImplementOutcomeSchema(t *testing.T) {
	cases := []struct {
		name    string
		outcome string
		want    string // part of the error; "" for none
	}{
		{"done", `{"kind":"done"}`, ""},
		{"done failing as the base does", `{"kind":"done","base_fails":"TestLogin fails the same on main"}`, ""},
		{"flaky", `{"kind":"flaky","flaky":{"checks":["test"],"on_base":[],"evidence":"red on main"}}`, ""},
		{"advanced", `{"kind":"advanced","advanced":"the lock order spans packages"}`, ""},
		{"reshape", `{"kind":"reshape","reshape":"sqlite.go is gone"}`, ""},
		{"already-done", `{"kind":"already-done","already_done":"cli/flags.go:12"}`, ""},
		{"cannot-reproduce", `{"kind":"cannot-reproduce","cannot_reproduce":"followed the steps"}`, ""},
		{"no kind", `{"advanced":"hard"}`, "kind"},
		{"unknown kind", `{"kind":"finished"}`, "one of its kinds"},
		{"kind without its field", `{"kind":"reshape"}`, "reshape"},
		{"blank field", `{"kind":"already-done","already_done":"  "}`, "already_done"},
		{"escalate without question", `{"kind":"escalate"}`, "question"},
		{"another kind's field", `{"kind":"done","advanced":"hard"}`, "advanced"},
		{"base failures on an escalation", `{"kind":"advanced","advanced":"hard","base_fails":"TestLogin"}`, "base_fails"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"outcome":` + tc.outcome + `,"title":"","summary":"","criteria":[],"derived":[],"choices":[],"answers":[],"tested":"","discovered":[],"notes":""}`
			_, err := schema.Decode[Implement]([]byte(raw))
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("got %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// TestOutcomeVariantsDecode checks every field a variant's schema allows has
// an Outcome field of the same json name and type, or a pointer to it, so
// json decoding keeps it.
func TestOutcomeVariantsDecode(t *testing.T) {
	outcome := map[string]reflect.Type{}
	ot := reflect.TypeFor[Outcome]()
	for i := range ot.NumField() {
		f := ot.Field(i)
		outcome[jsonName(f)] = f.Type
	}
	kinds := []string{OutcomeDone, OutcomeFlaky, OutcomeEscalate, OutcomeAdvanced,
		OutcomeReshape, OutcomeAlreadyDone, OutcomeCannotReproduce}
	for _, v := range outcomeVariants {
		t.Run(v.Tag, func(t *testing.T) {
			if !slices.Contains(kinds, v.Tag) {
				t.Errorf("tag %q is not an Outcome constant", v.Tag)
			}
			for i := range v.Fields.NumField() {
				f := v.Fields.Field(i)
				name := jsonName(f)
				got, ok := outcome[name]
				switch {
				case !ok:
					t.Errorf("%s.%s: Outcome has no %q field", v.Fields.Name(), f.Name, name)
				case got != f.Type && (got.Kind() != reflect.Pointer || got.Elem() != f.Type):
					t.Errorf("%s.%s: Outcome's %q is %s, want %s", v.Fields.Name(), f.Name, name, got, f.Type)
				}
			}
		})
	}
}

// jsonName is the name encoding/json gives the field.
func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" {
		return f.Name
	}
	return name
}
