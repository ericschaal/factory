package contract

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/schema"
)

// ImplementInput is what the dispatcher gathers before an implement run, new
// or changes. The run's clone of the repository is ready on the bead's
// branch; the run sets it up when it is new, edits, commits and tests there,
// and the dispatcher pushes and opens the PR.
type ImplementInput struct {
	Bead     Bead        `json:"bead"`
	Criteria []Criterion `json:"criteria"` // numbered from 1; none means derive them
	Mode     string      `json:"mode"`     // ModeNew or ModeChanges
	Branch   string      `json:"branch"`
	Base     string      `json:"base"`
	Worktree string      `json:"worktree"`
	Start    string      `json:"start"`        // HEAD when the run started
	PR       *PR         `json:"pr,omitempty"` // nil until a PR exists
	// Why changes mode runs: the review's open items, failed CI checks, or
	// an update from the base branch (Merge says how the dispatcher's merge
	// of it went).
	Items  []Item     `json:"items,omitempty"`
	Failed []CIFailed `json:"failed,omitempty"`
	Merge  string     `json:"merge,omitempty"` // "", "clean" or "conflicts"
	Answer string     `json:"answer,omitempty"`
	// Answers are all the lead's answers since the bead was queued, oldest
	// first.
	Answers []LeadAnswer `json:"answers,omitempty"`
	Test    string       `json:"test"` // the repo's test command
	Rules   string       `json:"rules,omitempty"`
	// HandUp: the run may hand the bead up to the advanced models.
	HandUp bool `json:"hand_up,omitempty"`
	// HandedUp is why the run before handed the bead up to this run's models.
	HandedUp string `json:"handed_up,omitempty"`
	// StoppedModel is the model of a stopped run whose commits and uncommitted
	// edits remain in the worktree, set when this run does not resume its session.
	StoppedModel string `json:"stopped_model,omitempty"`
	// Limit is the run's time limit; 0 for none.
	Limit time.Duration `json:"limit,omitempty"`
	// MainRed is the checks that had failed at the base branch's head when
	// the dispatcher last read them (pipeline.MainFailed); Known the open beads rated
	// urgent. With them the run tells a failure the factory already knows
	// from one its change made.
	MainRed []string       `json:"main_red,omitempty"`
	Known   []InFlightBead `json:"known,omitempty"`
}

// Implement outcomes. OutcomeAdvanced hands a bead up to the advanced models.
// OutcomeReshape sends a stale spec back to refinement. OutcomeAlreadyDone
// closes a bead whose work is already on the base branch, and
// OutcomeCannotReproduce a bug the run could not reproduce.
const (
	OutcomeDone            = "done"
	OutcomeFlaky           = "flaky"
	OutcomeEscalate        = "escalate"
	OutcomeAdvanced        = "advanced"
	OutcomeReshape         = "reshape"
	OutcomeAlreadyDone     = "already-done"
	OutcomeCannotReproduce = "cannot-reproduce"
)

// CIFailed is one failed check at the PR head.
type CIFailed struct {
	Check string `json:"check"`
	Link  string `json:"link"`
	Log   string `json:"log,omitempty"` // the end of the failed job's log
}

// Implement is an implement run's result.
type Implement struct {
	Outcome    Outcome        `json:"outcome" desc:"How the run ends: its kind, with that kind's own field and no other. done: committed, tests pass at the head. flaky: changes mode after a CI failure that is not yours, because it fails the same way on the untouched base branch or is a timeout or race in code the diff does not touch; nothing committed. escalate: the lead must decide. advanced: only when the brief allows it; the bead needs a stronger model. reshape: before a PR is open, the spec no longer fits the base branch and must go back to refinement. already-done: before a PR is open, the base branch already does what the bead asks. cannot-reproduce: before a PR is open, a bug bead whose bug you could not reproduce."`
	Title      string         `json:"title" desc:"The PR title in the repo's commit style, mentioning the bead id. Needed when there is no PR yet."`
	Summary    string         `json:"summary" desc:"Two or three lines: what changed and why."`
	Criteria   []Evidence     `json:"criteria" desc:"One entry per numbered criterion in the brief: how it is met."`
	Derived    []Derived      `json:"derived" desc:"Only when the brief has no criteria: the criteria you derived, each with how it is met."`
	Choices    []string       `json:"choices" desc:"Reversible decisions you made, one line each."`
	Answers    []EarlierCheck `json:"answers" desc:"One entry per review item in the brief: fixed, or why not."`
	Tested     string         `json:"tested" desc:"The full sha of the head you hand over, at which you ran the test command in this run: it passed, or failed only the way it fails on the untouched base branch (then give base_fails). Empty unless done."`
	Reproduced string         `json:"reproduced,omitempty" desc:"Only for a bug, with outcome done: the test that reproduces it, and the end of its run failing on the base branch and passing at the head; or, when no test can show the bug, why."`
	Discovered []BeadSpec     `json:"discovered" desc:"Problems outside this bead's scope, to file as new beads."`
	Notes      string         `json:"notes" desc:"Anything else the reviewer or lead should know. May be empty."`
	Problem
}

// Outcome is how an implement run ends: Kind, one of the Outcome constants,
// and the one field that kind gives. Its schema is a union, so a result
// cannot name a kind without its field, or give another kind's.
type Outcome struct {
	Kind            string    `json:"kind"`
	BaseFails       string    `json:"base_fails,omitempty"`
	Flaky           *Flaky    `json:"flaky,omitempty"`
	Question        *Question `json:"question,omitempty"`
	Advanced        string    `json:"advanced,omitempty"`
	Reshape         string    `json:"reshape,omitempty"`
	AlreadyDone     string    `json:"already_done,omitempty"`
	CannotReproduce string    `json:"cannot_reproduce,omitempty"`
}

// The shapes of Outcome, one per kind, as the agent fills them.
type (
	doneOutcome struct {
		BaseFails string `json:"base_fails,omitempty" desc:"Only when the test command failed at tested, and only the way it fails on the untouched base branch: the failing tests, the listed bead that owns them (or the one you put in discovered), and how you showed the base fails the same."`
	}
	flakyOutcome struct {
		Flaky Flaky `json:"flaky"`
	}
	escalateOutcome struct {
		Question Question `json:"question"`
	}
	advancedOutcome struct {
		Advanced string `json:"advanced" pattern:"\\S" desc:"The difficulty you found in the code that needs more reasoning, and what you tried."`
	}
	reshapeOutcome struct {
		Reshape string `json:"reshape" pattern:"\\S" desc:"One line saying what in the spec no longer fits the base branch, so refinement knows what to fix."`
	}
	alreadyDoneOutcome struct {
		AlreadyDone string `json:"already_done" pattern:"\\S" desc:"The commit, or file and line, on the base branch that already does what the bead asks."`
	}
	cannotReproduceOutcome struct {
		CannotReproduce string `json:"cannot_reproduce" pattern:"\\S" desc:"What you tried, the steps you followed and what happened instead of the bug, so a later report can start from there. The bead is closed with this text."`
	}
)

// outcomeVariants are Outcome's shapes, one per kind.
var outcomeVariants = []schema.Variant{
	{Tag: OutcomeDone, Fields: reflect.TypeFor[doneOutcome]()},
	{Tag: OutcomeFlaky, Fields: reflect.TypeFor[flakyOutcome]()},
	{Tag: OutcomeEscalate, Fields: reflect.TypeFor[escalateOutcome]()},
	{Tag: OutcomeAdvanced, Fields: reflect.TypeFor[advancedOutcome]()},
	{Tag: OutcomeReshape, Fields: reflect.TypeFor[reshapeOutcome]()},
	{Tag: OutcomeAlreadyDone, Fields: reflect.TypeFor[alreadyDoneOutcome]()},
	{Tag: OutcomeCannotReproduce, Fields: reflect.TypeFor[cannotReproduceOutcome]()},
}

// JSONSchema is Outcome's union, one shape per kind.
func (Outcome) JSONSchema() map[string]any {
	return schema.Union("kind", outcomeVariants...)
}

// Evidence is how one numbered criterion is met.
type Evidence struct {
	N        int    `json:"n" min:"1"`
	Evidence string `json:"evidence" min:"1" desc:"The test, file or command that shows it."`
}

// Derived is a criterion the run derived, with how it is met.
type Derived struct {
	Criterion string `json:"criterion" min:"1"`
	Evidence  string `json:"evidence" min:"1"`
}

// Flaky is the author's judgement that failed checks are flaky and unrelated.
type Flaky struct {
	Checks []string `json:"checks" min:"1" desc:"The failed checks, by the names in the brief."`
	// OnBase are the checks the base branch fails too: no bead is filed
	// for them as flaky, and the PR body says they fail only as it does.
	OnBase   []string `json:"on_base,omitempty" desc:"The checks among them whose failure you reproduced the same way on the untouched base branch. Leave out a timeout or race you did not reproduce there."`
	Evidence string   `json:"evidence" min:"1" desc:"Why: it fails the same way on the untouched base branch (name the listed bead that owns it, or the one you put in discovered), or it tests code the diff does not touch and the failure is a timeout or race."`
}

// BeadSpec is a bead to file.
type BeadSpec struct {
	Title       string   `json:"title" min:"1" desc:"Says the change, not the area."`
	Type        string   `json:"type" enum:"bug,task,feature,chore"`
	Priority    int      `json:"priority" min:"0" max:"4"`
	Description string   `json:"description" min:"1" desc:"What is wrong or wanted and why, in plain words."`
	Criteria    []string `json:"criteria" desc:"Acceptance criteria, each checkable yes or no."`
	Design      string   `json:"design" desc:"Likely files, the approach if clear, and what is out of scope."`
	Commit      string   `json:"commit,omitempty" pattern:"^([0-9a-f]{7,40})?$" desc:"Optional, a bug only, and only when you traced it: the sha of the base branch commit that introduced it, as git blame --first-parent shows. Leave it out when you did not trace it."`
}

// Worktree is what git says about the worktree after the run.
type Worktree struct {
	Head  string // HEAD sha
	Clean bool   // nothing uncommitted, no merge in progress
	Ahead int    // commits on HEAD that the base does not have
}

// Check holds a structurally valid result against the input and the
// worktree after the run.
func (r Implement) Check(in ImplementInput, wt Worktree) error {
	var errs []string
	// The schema's union already ties each kind to its own field.
	if q := r.Outcome.Question; q != nil {
		q.checkEscalation("/outcome/question", []string{ThenClose}, in.Answers, &errs)
	}
	switch r.Outcome.Kind {
	case OutcomeDone:
		r.checkDone(in, wt, &errs)
	case OutcomeAdvanced:
		if !in.HandUp {
			addf(&errs, "/outcome: the brief does not allow a hand-up; finish the bead, or escalate")
		}
		if !wt.Clean {
			addf(&errs, "/outcome: advanced, but the worktree has uncommitted changes or an unfinished merge; commit or discard them")
		}
	case OutcomeReshape:
		if in.PR != nil {
			addf(&errs, "/outcome: reshape is only before a PR is open; PR #%d is open, so update it or escalate", in.PR.Number)
		}
	case OutcomeAlreadyDone:
		if in.PR != nil {
			addf(&errs, "/outcome: already-done is only before a PR is open; PR #%d is open, so escalate with then: close if it should be closed", in.PR.Number)
		}
	case OutcomeCannotReproduce:
		if in.Bead.Type != "bug" {
			addf(&errs, "/outcome: cannot-reproduce is only for a bead of type bug, not %q; finish it, or escalate", in.Bead.Type)
		}
		if in.PR != nil {
			addf(&errs, "/outcome: cannot-reproduce is only before a PR is open; PR #%d is open, so escalate with then: close if it should be closed", in.PR.Number)
		}
	case OutcomeFlaky:
		r.checkFlaky(in, wt, &errs)
	}
	if r.Outcome.Kind != OutcomeDone && r.Tested != "" {
		addf(&errs, "/tested: given with outcome %s; tested is for done only, so if the work is finished and tested, return done", r.Outcome.Kind)
	}
	seen := map[string]bool{}
	for i, b := range r.Discovered {
		k := strings.ToLower(strings.TrimSpace(b.Title))
		if seen[k] {
			addf(&errs, "/discovered/%d/title: %q is listed twice", i, b.Title)
		}
		seen[k] = true
	}
	return joinErrs(errs)
}

func (r Implement) checkDone(in ImplementInput, wt Worktree, errs *[]string) {
	if !wt.Clean {
		addf(errs, "/outcome: done, but the worktree has uncommitted changes or an unfinished merge; commit or discard them")
	}
	if wt.Ahead == 0 {
		addf(errs, "/outcome: done, but the branch has no commits beyond %s", in.Base)
	}
	// A review item may already be met at the start head (the reviewer
	// misread it, or only the PR body was off, which the result rewrites),
	// so review items need no commit; a CI failure or a conflict does. A
	// commit the PR lacks counts, though an earlier round made it: done
	// pushes it.
	if since := in.handedOver(); in.Mode == ModeChanges && wt.Head == since && len(in.Items) == 0 {
		addf(errs, "/outcome: done in changes mode, but nothing was committed since %s; fix it, or escalate", short(since))
	}
	if r.Tested != wt.Head {
		addf(errs, "/tested: %q is not the head %s; run the tests at the head you hand over and give that sha", r.Tested, wt.Head)
	}
	if in.PR == nil && strings.TrimSpace(r.Title) == "" {
		addf(errs, "/title: there is no PR yet, so give its title")
	}
	if strings.TrimSpace(r.Summary) == "" {
		addf(errs, "/summary: say what changed and why")
	}
	if in.Bead.Type == "bug" && strings.TrimSpace(r.Reproduced) == "" {
		addf(errs, "/reproduced: this bead is a bug, so give the test that reproduces it with its failing run on %s and its passing run at the head, or why no test can", in.Base)
	}
	nums := make([]int, len(in.Criteria))
	for i, c := range in.Criteria {
		nums[i] = c.N
	}
	coverage("/criteria", "criterion", nums, r.Criteria, func(e Evidence) int { return e.N }, errs)
	switch {
	case len(in.Criteria) == 0 && len(r.Derived) == 0:
		addf(errs, "/derived: the bead has no criteria; derive them (only when one reading is reasonable), or escalate")
	case len(in.Criteria) > 0 && len(r.Derived) > 0:
		addf(errs, "/derived: the bead has criteria; leave derived empty")
	}
	items := make([]int, len(in.Items))
	for i, it := range in.Items {
		items[i] = it.N
	}
	coverage("/answers", "review item", items, r.Answers, func(c EarlierCheck) int { return c.N }, errs)
}

func (r Implement) checkFlaky(in ImplementInput, wt Worktree, errs *[]string) {
	if len(in.Failed) == 0 {
		addf(errs, "/outcome: flaky, but no check failed; only a CI failure can be flaky")
	}
	if in.Merge != "" {
		addf(errs, "/outcome: flaky, but the dispatcher merged %s into the branch, so the failed checks ran on an older base; return done to push the merge and run CI on it", in.Base)
	} else if wt.Head != in.Start || !wt.Clean {
		addf(errs, "/outcome: flaky changes nothing, but the worktree moved from %s; reset it, or fix the failure and return done", short(in.Start))
	}
	if r.Outcome.Flaky == nil {
		return
	}
	failed := make([]string, len(in.Failed))
	for i, f := range in.Failed {
		failed[i] = f.Check
	}
	for i, c := range r.Outcome.Flaky.Checks {
		if !slices.Contains(failed, c) {
			addf(errs, "/outcome/flaky/checks/%d: %q did not fail; the failed checks are %s", i, c, strings.Join(failed, ", "))
		}
	}
	for i, c := range r.Outcome.Flaky.OnBase {
		if !slices.Contains(r.Outcome.Flaky.Checks, c) {
			addf(errs, "/outcome/flaky/on_base/%d: %q is not in checks", i, c)
		}
	}
}

// FlakyBody is the open PR's body with its Checks section saying which
// failed checks fail only the way the base branch's do, from a flaky
// result; "" when the result names none.
func (r Implement) FlakyBody(in ImplementInput) string {
	if in.PR == nil || r.Outcome.Flaky == nil || len(r.Outcome.Flaky.OnBase) == 0 {
		return ""
	}
	checks := fmt.Sprintf("CI at %s: %s fail only the way they fail on %s: %s", short(in.Start), strings.Join(r.Outcome.Flaky.OnBase, ", "), in.Base, oneLine(r.Outcome.Flaky.Evidence))
	return ReplaceSection(in.PR.Body, "Checks", checks)
}

// PRBody renders the PR body from a done result: a new run opens the PR with
// it, and a later run replaces the body with its own. The reviewer reads the
// "Derived acceptance criteria" section when the bead had none.
func (r Implement) PRBody(in ImplementInput, filed []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Bead: %s — %s\n\n%s\n", in.Bead.ID, in.Bead.Title, strings.TrimSpace(r.Summary))
	text := map[int]string{}
	for _, c := range in.Criteria {
		text[c.N] = c.Text
	}
	if len(r.Criteria) > 0 {
		b.WriteString("\n## Acceptance criteria\n")
		for _, e := range r.Criteria {
			fmt.Fprintf(&b, "- [x] %s — %s\n", oneLine(text[e.N]), oneLine(e.Evidence))
		}
	}
	if len(r.Derived) > 0 {
		b.WriteString("\n## Derived acceptance criteria\n")
		for _, d := range r.Derived {
			fmt.Fprintf(&b, "- [x] %s — %s\n", oneLine(d.Criterion), oneLine(d.Evidence))
		}
	}
	if rep := strings.TrimSpace(r.Reproduced); rep != "" {
		fmt.Fprintf(&b, "\n## Reproduction\n%s\n", rep)
	}
	if len(r.Choices) > 0 {
		b.WriteString("\n## Choices made\n")
		for _, c := range r.Choices {
			fmt.Fprintf(&b, "- %s\n", oneLine(c))
		}
	}
	if in.PR != nil { // the body is rewritten: keep the beads earlier runs filed
		var earlier []string
		for _, id := range strings.Split(Section(in.PR.Body, "Filed"), ",") {
			if id = strings.TrimSpace(id); id != "" && !slices.Contains(filed, id) {
				earlier = append(earlier, id)
			}
		}
		filed = append(earlier, filed...)
	}
	if len(filed) > 0 {
		fmt.Fprintf(&b, "\n## Filed\n%s\n", strings.Join(filed, ", "))
	}
	test := "The repo's checks"
	if in.Test != "" {
		test = "`" + in.Test + "`"
	}
	if bf := strings.TrimSpace(r.Outcome.BaseFails); bf != "" {
		fmt.Fprintf(&b, "\n## Checks\n%s: at %s, fails only the way it fails on %s: %s\n", test, short(r.Tested), in.Base, oneLine(bf))
	} else {
		fmt.Fprintf(&b, "\n## Checks\n%s: passed locally at %s\n", test, short(r.Tested))
	}
	if n := strings.TrimSpace(r.Notes); n != "" {
		fmt.Fprintf(&b, "\n## Notes\n%s\n", n)
	}
	return b.String()
}

// Reply renders the PR comment a changes run leaves: the review's items
// answered by number.
func (r Implement) Reply(marker string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Changes for the review** (head %s)\n\n%s\n", short(r.Tested), strings.TrimSpace(r.Summary))
	if len(r.Answers) > 0 {
		b.WriteString("\n")
		for _, a := range r.Answers {
			state := "fixed"
			if !a.Fixed {
				state = "not changed"
			}
			fmt.Fprintf(&b, "%d. %s — %s\n", a.N, state, oneLine(a.Note))
		}
	}
	if n := strings.TrimSpace(r.Notes); n != "" {
		fmt.Fprintf(&b, "\n%s\n", n)
	}
	fmt.Fprintf(&b, "\n%s\n", marker)
	return b.String()
}

// handedOver is the last head the dispatcher handed on: the PR's head, or
// before there is a PR, the head the run started at.
func (in ImplementInput) handedOver() string {
	if in.PR != nil {
		return in.PR.Head
	}
	return in.Start
}

// Brief renders the input as the implement run reads it.
func (in ImplementInput) Brief() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Implement brief: %s — %s\n\n", in.Bead.ID, in.Bead.Title)
	in.briefSetting(&b)
	in.briefBead(&b)
	in.briefChanges(&b)
	in.briefMerge(&b)
	in.briefKnown(&b)
	in.briefNotes(&b)
	return b.String()
}

// briefSetting is the brief's list of where and how the run works.
func (in ImplementInput) briefSetting(b *strings.Builder) {
	fmt.Fprintf(b, "- Mode: %s.\n", in.Mode)
	if in.Bead.Type != "" {
		fmt.Fprintf(b, "- Bead type: %s.\n", in.Bead.Type)
	}
	fmt.Fprintf(b, "- Worktree: %s, your own clone of the repository, on branch %s (base %s), at %s. Work only there, and commit there: the dispatcher takes the branch from it.\n", in.Worktree, in.Branch, in.Base, in.Start)
	if m := oneLine(in.StoppedModel); m != "" {
		fmt.Fprintf(b, "- A run on %s was stopped before it finished; its commits and uncommitted edits are in the worktree. Check them (`git status`, `git log`) rather than starting over.\n", m)
	}
	if in.PR != nil {
		fmt.Fprintf(b, "- PR #%d: %s. A done result replaces its body: describe the whole PR as it stands at the head you hand over.\n", in.PR.Number, in.PR.URL)
		if in.Start != in.PR.Head {
			fmt.Fprintf(b, "- The worktree has commits the PR (at %s) lacks, from an earlier round that stopped before handing them over. A done result pushes them: check them rather than redo them.\n", short(in.PR.Head))
		}
	} else {
		b.WriteString("- No PR yet: the dispatcher opens it from your result.\n")
	}
	if in.Test != "" {
		fmt.Fprintf(b, "- Test command: `%s`. It must pass at the head you hand over, or fail only the way it fails on the untouched base branch.\n", in.Test)
	} else {
		b.WriteString("- No test command is configured: run the checks the repo's docs give. They must pass at the head you hand over, or fail only the way they fail on the untouched base branch.\n")
	}
	if l := limitLine(in.Limit, "A run that reaches it is stopped, and the next run continues from what you left in the worktree."); l != "" {
		b.WriteString("- " + l)
	}
}

// briefBead is the bead and its criteria.
func (in ImplementInput) briefBead(b *strings.Builder) {
	fmt.Fprintf(b, "\n## Bead\n\n%s\n", strings.TrimSpace(in.Bead.Description))
	if d := strings.TrimSpace(in.Bead.Design); d != "" {
		fmt.Fprintf(b, "\n### Design (scope)\n\n%s\n", d)
	}
	if len(in.Criteria) == 0 {
		b.WriteString("\n## Acceptance criteria\n\nNone. Derive them, only when one reading is reasonable; otherwise escalate.\n")
	} else {
		b.WriteString("\n## Acceptance criteria\n\n")
		for _, c := range in.Criteria {
			fmt.Fprintf(b, "%d. %s\n", c.N, oneLine(c.Text))
		}
	}
}

// briefChanges is why a changes run runs: the review's items and failed CI.
func (in ImplementInput) briefChanges(b *strings.Builder) {
	if len(in.Items) > 0 {
		b.WriteString("\n## Review items to answer\n\nAn item already met at the start head needs no commit: answer it fixed and say where.\n\n")
		for _, it := range in.Items {
			w := ""
			if it.Where() != "" {
				w = it.Where() + " — "
			}
			fmt.Fprintf(b, "%d. [%s] %s%s → %s\n", it.N, it.Kind, w, oneLine(it.Problem), oneLine(it.Fix))
		}
	}
	if len(in.Failed) > 0 {
		b.WriteString("\n## CI failed at the PR head\n")
		for _, f := range in.Failed {
			fmt.Fprintf(b, "\n### %s\n%s\n", f.Check, f.Link)
			if l := strings.TrimSpace(f.Log); l != "" {
				fmt.Fprintf(b, "\n```\n%s\n```\n", l)
			}
		}
	}
}

// briefMerge is how the dispatcher's update from the base branch went.
func (in ImplementInput) briefMerge(b *strings.Builder) {
	switch {
	case in.Merge == "clean" && len(in.Failed) > 0:
		fmt.Fprintf(b, "\n## Update from %s\n\n%s had moved on since the checks above ran. The dispatcher merged origin/%s into the branch here without conflicts and committed it, so a failure that came from %s may be gone: run the tests first, fix what still fails, and return done, which pushes the merge and runs CI again.\n", in.Base, in.Base, in.Base, in.Base)
	case in.Merge == "clean":
		fmt.Fprintf(b, "\n## Update from %s\n\nThe branch conflicted with %s on GitHub. The dispatcher merged origin/%s into it here without conflicts: run the tests, fix what the merge broke, and commit.\n", in.Base, in.Base, in.Base)
	case in.Merge == "conflicts":
		fmt.Fprintf(b, "\n## Update from %s\n\nThe dispatcher started merging origin/%s into the branch; it stopped on conflicts (`git status`). Resolve them inside the bead's scope, commit the merge, and run the tests. No rebase, no force.\n", in.Base, in.Base)
	}
}

// briefKnown is what the factory already knows is broken: the checks red on
// the base branch and the open beads that own a breakage.
func (in ImplementInput) briefKnown(b *strings.Builder) {
	if len(in.MainRed) == 0 && len(in.Known) == 0 {
		return
	}
	b.WriteString("\n## Known failures\n\nA test that fails the same way on the untouched base branch is not yours to fix and not a question for the lead: show it fails there too, name the bead below that owns it (or put it in discovered when none does), state the gap in your result, and hand over.\n")
	if len(in.MainRed) > 0 {
		fmt.Fprintf(b, "\nRed on %s when the dispatcher last read its checks: %s.\n", in.Base, strings.Join(in.MainRed, ", "))
	}
	if len(in.Known) > 0 {
		b.WriteString("\nOpen beads rated urgent:\n\n")
		for _, k := range in.Known {
			fmt.Fprintf(b, "- %s: %s\n", k.ID, oneLine(k.Title))
		}
	}
}

// briefNotes are the hand-up, the lead's answer and the repo's rules.
func (in ImplementInput) briefNotes(b *strings.Builder) {
	if h := strings.TrimSpace(in.HandedUp); h != "" {
		fmt.Fprintf(b, "\n## Handed up\n\nThe run before you, on a default model, handed this bead up to the advanced models: %s\n", h)
	}
	if in.HandUp {
		b.WriteString("\n## Hand-up\n\nYou run on a default model. If the bead needs more reasoning than you can give it, return `advanced` once with the difficulty you found, as soon as it is clear; the next run starts on an advanced model in this worktree, with your commits.\n")
	}
	if a := strings.TrimSpace(in.Answer); a != "" {
		fmt.Fprintf(b, "\n## The lead's answer\n\nIt overrides your own reading of the bead.\n\n%s\n", a)
	}
	briefAnswers(b, in.Answers)
	if r := strings.TrimSpace(in.Rules); r != "" {
		fmt.Fprintf(b, "\n## AGENTS.md\n\n%s\n", r)
	}
}
