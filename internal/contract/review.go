package contract

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// ReviewInput is what the dispatcher gathers before a review run: the facts
// a reviewer would otherwise collect by hand. It is saved next to the run's
// log, so a result can be checked against it after a dispatcher restart.
type ReviewInput struct {
	Bead      Bead        `json:"bead"`
	Criteria  []Criterion `json:"criteria"` // numbered from 1
	Derived   bool        `json:"derived"`  // the bead had none; these are the PR's derived criteria
	PR        PR          `json:"pr"`
	Round     int         `json:"round"`
	MaxRounds int         `json:"max_rounds"`
	LastRound int         `json:"last_round"` // the hard cap on rounds
	Checks    []string    `json:"checks"`     // the checks that passed at PR.Head
	Worktree  string      `json:"worktree"`
	Changed   []string    `json:"changed"` // files the PR changes
	// On a re-review: the last reviewed head, the files the PR itself changed
	// since then (not what a merge of the base brought in), and the earlier
	// review's open items.
	LastReviewed string   `json:"last_reviewed,omitempty"`
	ChangedSince []string `json:"changed_since,omitempty"`
	Earlier      []Item   `json:"earlier,omitempty"`
	NextItem     int      `json:"next_item"`        // number of the first new item
	Answer       string   `json:"answer,omitempty"` // the lead's answer since the last review
	// Answers are all the lead's answers since the bead was queued, oldest
	// first.
	Answers []LeadAnswer `json:"answers,omitempty"`
	Rules   string       `json:"rules,omitempty"` // AGENTS.md on the base branch; CLAUDE.md loads by itself
	// Allowed are the risks the lead allowed the bead (beadtype.Risks names).
	Allowed []string `json:"allowed,omitempty"`
	// Goal is the product brief goal the bead serves, nil for none, and
	// Covered the risks the bead was shaped with as covered by it. The
	// review claims cover itself, from the diff and the goal's words.
	Goal    *Goal     `json:"goal,omitempty"`
	Covered []Covered `json:"covered,omitempty"`
	// Limit is the run's time limit; 0 for none.
	Limit time.Duration `json:"limit,omitempty"`
}

// Bead is the part of a bead a run reads.
type Bead struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Type        string `json:"type,omitempty"` // bug, task, feature, chore, epic
	Description string `json:"description"`
	Design      string `json:"design"`
}

// PR is the pull request under review.
type PR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Base   string `json:"base"`
	Head   string `json:"head"` // the sha under review
}

// Criterion is one numbered acceptance criterion.
type Criterion struct {
	N    int    `json:"n"`
	Text string `json:"text"`
}

// Review verdicts. VerdictNone is a stored review that gave no verdict.
const (
	VerdictMerge    = "merge"
	VerdictChanges  = "changes"
	VerdictEscalate = "escalate"
	VerdictNone     = "none"
)

// Review is a review run's result.
type Review struct {
	Verdict   string           `json:"verdict" enum:"merge,changes,escalate" desc:"merge: every criterion met and nothing open. changes: at least one open item. escalate: the lead must decide (question required)."`
	Criteria  []CriterionCheck `json:"criteria" desc:"One entry per numbered acceptance criterion in the brief."`
	Earlier   []EarlierCheck   `json:"earlier" desc:"One entry per earlier item in the brief; empty in round 1."`
	Changes   []Change         `json:"changes" desc:"New items that block the merge. Empty for merge."`
	Followups []Followup       `json:"followups" desc:"Only in a merge verdict: bugs this PR leaves in place, and at most 2 improvements worth a bead. Nits go in notes."`
	Question  *Question        `json:"question,omitempty" desc:"Only with verdict escalate."`
	Notes     string           `json:"notes" desc:"Anything else the author or lead should know. May be empty."`
	Risks     Risks            `json:"risks" desc:"Every risk the change at the head carries, whether or not the bead allows it, judged from the diff. Empty for none."`
	Covered   CoveredRisks     `json:"covered"`
	Problem
}

// CriterionCheck answers one acceptance criterion.
type CriterionCheck struct {
	N        int    `json:"n" min:"1" desc:"The criterion's number in the brief."`
	Met      bool   `json:"met"`
	Evidence string `json:"evidence" min:"1" desc:"The file, test or command that shows it, or what is missing."`
}

// EarlierCheck answers one earlier review item at the new head.
type EarlierCheck struct {
	N     int    `json:"n" min:"1" desc:"The earlier item's number."`
	Fixed bool   `json:"fixed" desc:"Fixed at the head, or answered well enough by the author."`
	Note  string `json:"note" min:"1" desc:"What you checked."`
}

// Change is one blocking item.
type Change struct {
	Kind    string `json:"kind" enum:"criterion,scope,structure,bug,tests,rules"`
	File    string `json:"file" desc:"Repo-relative path the item is about, or empty when it is about no one file (commits, PR body)."`
	Line    int    `json:"line" min:"0" desc:"Line in File at the head, 0 for none."`
	Problem string `json:"problem" min:"1"`
	Fix     string `json:"fix" min:"1" desc:"What to do, concrete enough to act on. For structure, the restructure."`
}

// Item is a numbered change. Numbers stay with an item across rounds.
type Item struct {
	N int `json:"n"`
	Change
}

// Where is the item's location, for humans.
func (c Change) Where() string {
	switch {
	case c.File == "":
		return ""
	case c.Line > 0:
		return fmt.Sprintf("%s:%d", c.File, c.Line)
	}
	return c.File
}

// Check holds a structurally valid review against its input. exists reports
// whether a repo-relative path exists at the reviewed head.
func (r Review) Check(in ReviewInput, exists func(string) bool) error {
	var errs []string
	criteria := make([]int, len(in.Criteria))
	for i, c := range in.Criteria {
		criteria[i] = c.N
	}
	coverage("/criteria", "criterion", criteria, r.Criteria, func(c CriterionCheck) int { return c.N }, &errs)
	earlier := make([]int, len(in.Earlier))
	for i, it := range in.Earlier {
		earlier[i] = it.N
	}
	coverage("/earlier", "earlier item", earlier, r.Earlier, func(c EarlierCheck) int { return c.N }, &errs)

	r.checkVerdict(in, &errs)
	if (r.Verdict == VerdictEscalate) != (r.Question != nil) {
		addf(&errs, "/question: give a question with verdict escalate, and only then")
	}
	if r.Question != nil {
		r.Question.check("/question", nil, &errs)
	}
	r.checkChanges(in, exists, &errs)
	if r.Verdict != VerdictMerge && len(r.Followups) > 0 {
		addf(&errs, "/followups: only a merge verdict names follow-ups; leave them empty and put anything worth saying in notes")
	}
	checkFollowups(r.Followups, &errs)
	errs = append(errs, CheckCovered(in.Goal, nil, r.Covered)...)
	for i, c := range r.Covered {
		if !slices.Contains(r.Risks, string(c.Risk)) {
			addf(&errs, "/covered/%d/risk: %s is not in risks; covered names only risks the change carries", i, c.Risk)
		}
	}
	return joinErrs(errs)
}

// checkVerdict holds the verdict to the criteria and items answered.
func (r Review) checkVerdict(in ReviewInput, errs *[]string) {
	unmet := slices.ContainsFunc(r.Criteria, func(c CriterionCheck) bool { return !c.Met })
	open := slices.ContainsFunc(r.Earlier, func(c EarlierCheck) bool { return !c.Fixed })
	switch r.Verdict {
	case VerdictMerge:
		if len(in.Criteria) == 0 && strings.TrimSpace(in.Answer) == "" {
			addf(errs, "/verdict: merge needs acceptance criteria to check, and the brief has none: escalate")
		}
		if unmet {
			addf(errs, "/verdict: merge with an unmet criterion; use changes")
		}
		if open {
			addf(errs, "/verdict: merge with an earlier item still open; use changes")
		}
		if len(r.Changes) > 0 {
			addf(errs, "/verdict: merge with changes listed; use changes")
		}
	case VerdictChanges:
		if !open && len(r.Changes) == 0 {
			addf(errs, "/verdict: changes with no open earlier item and no new change; use merge")
		}
	}
}

// checkChanges holds each new item to a file at the head that it may be
// raised on.
func (r Review) checkChanges(in ReviewInput, exists func(string) bool, errs *[]string) {
	changedSince := map[string]bool{}
	for _, f := range in.ChangedSince {
		changedSince[f] = true
	}
	for i, c := range r.Changes {
		p := fmt.Sprintf("/changes/%d", i)
		if c.File == "" {
			if c.Line > 0 {
				addf(errs, "%s/line: a line needs a file", p)
			}
			continue
		}
		if !exists(c.File) {
			addf(errs, "%s/file: %q does not exist at the reviewed head %s (use a repo-relative path)", p, c.File, short(in.PR.Head))
			continue
		}
		// Once a review is anchored, new scope, structure, test and rule items
		// are only for code the PR changed since the last review: what the
		// earlier review saw and passed stays passed, whatever its verdict.
		// Bugs and unmet criteria are always fair.
		if in.anchored() && !changedSince[c.File] && c.Kind != "bug" && c.Kind != "criterion" {
			addf(errs, "%s: a %s item on %s, which the PR has not changed since the last reviewed head %s; the earlier review passed it (only bugs and unmet criteria may be raised there)", p, c.Kind, c.File, short(in.LastReviewed))
		}
	}
}

// coverage checks that every wanted number is answered exactly once, and
// nothing else is.
func coverage[T any](path, what string, want []int, got []T, n func(T) int, errs *[]string) {
	seen := map[int]int{}
	for i, g := range got {
		k := n(g)
		if !slices.Contains(want, k) {
			*errs = append(*errs, fmt.Sprintf("%s/%d/n: there is no %s %d in the brief", path, i, what, k))
			continue
		}
		seen[k]++
		if seen[k] == 2 {
			*errs = append(*errs, fmt.Sprintf("%s: %s %d is answered more than once", path, what, k))
		}
	}
	for _, k := range want {
		if seen[k] == 0 {
			*errs = append(*errs, fmt.Sprintf("%s: %s %d is not answered", path, what, k))
		}
	}
}

// ReviewRecord is a review as the dispatcher applied it: the stored part of
// the review's run record, and what the GitHub review shows.
type ReviewRecord struct {
	Verdict   string           `json:"verdict"`
	Round     int              `json:"round"`
	Criteria  []CriterionCheck `json:"criteria"`
	Earlier   []EarlierCheck   `json:"earlier,omitempty"`
	Items     []Item           `json:"items,omitempty"` // every open item, numbered
	Followups []Followup       `json:"followups,omitempty"`
	Question  *Question        `json:"question,omitempty"`
	Notes     string           `json:"notes,omitempty"`
	// Risks are what the reviewer found the change carries; NewRisks those of
	// them the bead was not allowed, which went to the lead.
	Risks    []string `json:"risks,omitempty"`
	NewRisks []string `json:"new_risks,omitempty"`
	// Covered are the risks of Risks the bead's goal covers, with the goal's
	// words the reviewer quoted.
	Covered []Covered `json:"covered,omitempty"`
}

// Reviewed reports whether the record holds a verdict.
func (rr ReviewRecord) Reviewed() bool {
	switch rr.Verdict {
	case "", VerdictNone:
		return false
	}
	return true
}

// Handoff is the record's short summary for the next run.
func (rr ReviewRecord) Handoff() string {
	switch rr.Verdict {
	case VerdictMerge:
		return "approved"
	case VerdictEscalate:
		if rr.Question != nil {
			return "escalated: " + oneLine(rr.Question.Proposal)
		}
		return "escalated"
	}
	var b strings.Builder
	for _, it := range rr.Items {
		w := it.Where()
		if w != "" {
			w += " — "
		}
		fmt.Fprintf(&b, "%d. %s%s → %s\n", it.N, w, oneLine(it.Problem), oneLine(it.Fix))
	}
	return strings.TrimSpace(b.String())
}

// Body renders the GitHub review. marker identifies the run, so a repeated
// apply does not post twice.
func (rr ReviewRecord) Body(in ReviewInput, marker string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Factory review: %s** (round %d)\nReviewed head: %s\n", strings.ToUpper(rr.Verdict), rr.Round, in.PR.Head)
	head := "Acceptance criteria"
	if in.Derived {
		head = "Acceptance criteria (derived in the PR)"
	}
	fmt.Fprintf(&b, "\n## %s\n", head)
	text := map[int]string{}
	for _, c := range in.Criteria {
		text[c.N] = c.Text
	}
	for _, c := range rr.Criteria {
		mark := " "
		if c.Met {
			mark = "x"
		}
		fmt.Fprintf(&b, "- [%s] %s — %s\n", mark, oneLine(text[c.N]), oneLine(c.Evidence))
	}
	if len(rr.Earlier) > 0 {
		b.WriteString("\n## Earlier items\n")
		for _, e := range rr.Earlier {
			state := "still open"
			if e.Fixed {
				state = "fixed"
			}
			fmt.Fprintf(&b, "- %d. %s — %s\n", e.N, state, oneLine(e.Note))
		}
	}
	if len(rr.Items) > 0 {
		b.WriteString("\n## Changes requested\n")
		for _, it := range rr.Items {
			w := ""
			if it.Where() != "" {
				w = "`" + it.Where() + "` — "
			}
			fmt.Fprintf(&b, "%d. %s%s → %s\n", it.N, w, oneLine(it.Problem), oneLine(it.Fix))
		}
	}
	if len(rr.Risks) > 0 {
		fmt.Fprintf(&b, "\n## Risks\n%s\n", strings.Join(rr.Risks, ", "))
		for _, l := range CoveredLines(rr.Covered) {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	if rr.Question != nil {
		fmt.Fprintf(&b, "\n## Question for the lead\n```\n%s\n```\n", rr.Question.Text())
	}
	if len(rr.Followups) > 0 {
		b.WriteString("\n## Follow-ups\n")
		for _, f := range rr.Followups {
			fmt.Fprintf(&b, "- %s (%s, P%d): %s\n", oneLine(f.Title), f.Type, f.Priority, oneLine(f.Why))
		}
	}
	if n := strings.TrimSpace(rr.Notes); n != "" {
		fmt.Fprintf(&b, "\n## Notes\n%s\n", n)
	}
	fmt.Fprintf(&b, "\n%s\n", marker)
	return b.String()
}

// Cap is the hard cap on rounds. An input saved before last_round existed
// has none, and its cap is the budget, as it was then.
func (in ReviewInput) Cap() int {
	if in.LastRound == 0 {
		return in.MaxRounds
	}
	return in.LastRound
}

// anchored reports whether the review follows an earlier one: a later round,
// or a re-review after a merge or escalate verdict, which spends no round.
func (in ReviewInput) anchored() bool {
	return in.Round > 1 || in.LastReviewed != ""
}

// Brief renders the input as the review run reads it. The diffs are files
// next to it: pr.diff, and since.diff when the input names the last reviewed
// head.
func (in ReviewInput) Brief() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Review brief: %s — %s\n\n", in.Bead.ID, in.Bead.Title)
	fmt.Fprintf(&b, "- Round %d of %d.\n", in.Round, in.Cap())
	if in.Bead.Type != "" {
		fmt.Fprintf(&b, "- Bead type: %s.\n", in.Bead.Type)
	}
	fmt.Fprintf(&b, "- PR #%d %q: %s\n", in.PR.Number, in.PR.Title, in.PR.URL)
	fmt.Fprintf(&b, "- Head under review: %s, on base %s. It is checked out in the working directory %s, on a branch of its own.\n", in.PR.Head, in.PR.Base, in.Worktree)
	fmt.Fprintf(&b, "- CI: every required check passed at the head (%s).\n", strings.Join(in.Checks, ", "))
	b.WriteString("- The PR's diff against its base is `pr.diff`, next to this brief.\n")
	switch {
	case in.LastReviewed != "":
		fmt.Fprintf(&b, "- Last reviewed head: %s. The PR's own changes since then are `since.diff` (a merge of %s is left out). Files: %s.\n",
			in.LastReviewed, in.PR.Base, list(in.ChangedSince))
	case in.anchored():
		b.WriteString("- Last reviewed head: unavailable, so you have only `pr.diff`, and every file the PR changes counts as changed since the last review.\n")
	}
	if l := limitLine(in.Limit, "A review that reaches it is stopped and starts over in a fresh run."); l != "" {
		b.WriteString("- " + l)
	}
	fmt.Fprintf(&b, "\n## Bead\n\n%s\n", strings.TrimSpace(in.Bead.Description))
	if d := strings.TrimSpace(in.Bead.Design); d != "" {
		fmt.Fprintf(&b, "\n### Design (scope)\n\n%s\n", d)
	}
	switch {
	case len(in.Criteria) == 0:
		b.WriteString("\n## Acceptance criteria\n\nNone: neither the bead nor the PR lists any.\n")
	case in.Derived:
		b.WriteString("\n## Acceptance criteria (derived in the PR; the bead had none)\n\n")
	default:
		b.WriteString("\n## Acceptance criteria\n\n")
	}
	for _, c := range in.Criteria {
		fmt.Fprintf(&b, "%d. %s\n", c.N, oneLine(c.Text))
	}
	if len(in.Earlier) > 0 {
		b.WriteString("\n## Earlier items (still open after the last review)\n\n")
		for _, it := range in.Earlier {
			w := ""
			if it.Where() != "" {
				w = it.Where() + " — "
			}
			fmt.Fprintf(&b, "%d. [%s] %s%s → %s\n", it.N, it.Kind, w, oneLine(it.Problem), oneLine(it.Fix))
		}
	}
	if a := strings.TrimSpace(in.Answer); a != "" {
		fmt.Fprintf(&b, "\n## The lead's answer\n\n%s\n", a)
	}
	briefAnswers(&b, in.Answers)
	fmt.Fprintf(&b, "\n## Risks the lead allowed\n\n%s\n", list(in.Allowed))
	b.WriteString("\n## Product brief goal the bead serves\n\n")
	if g := in.Goal; g != nil {
		fmt.Fprintf(&b, "`%s`: %s Done when: %s\n", g.ID, strings.TrimSpace(g.Goal), strings.TrimSpace(g.Done))
	} else {
		b.WriteString("none\n")
	}
	if len(in.Covered) > 0 {
		b.WriteString("\nThe bead was shaped with these risks as covered by it; judge the diff, not this claim:\n")
		for _, l := range CoveredLines(in.Covered) {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	if r := strings.TrimSpace(in.Rules); r != "" {
		fmt.Fprintf(&b, "\n## AGENTS.md on %s\n\n%s\n", in.PR.Base, r)
	}
	fmt.Fprintf(&b, "\n## Files the PR changes\n\n%s\n", list(in.Changed))
	fmt.Fprintf(&b, "\n## PR description\n\n%s\n", strings.TrimSpace(in.PR.Body))
	return b.String()
}

func list(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}

// ParseCriteria reads a checklist ("- [ ] item", "- [x] item", "- item" or
// "1. item") into numbered criteria. Text with no list items is one
// criterion.
func ParseCriteria(text string) []Criterion {
	var out []Criterion
	for _, ln := range strings.Split(text, "\n") {
		t := strings.TrimSpace(ln)
		item, ok := listItem(t)
		if !ok {
			if len(out) > 0 && t != "" && ln != t {
				out[len(out)-1].Text += " " + t // an indented continuation line
			}
			continue
		}
		if item != "" {
			out = append(out, Criterion{N: len(out) + 1, Text: item})
		}
	}
	if len(out) == 0 && strings.TrimSpace(text) != "" {
		out = []Criterion{{N: 1, Text: oneLine(text)}}
	}
	return out
}

func listItem(t string) (string, bool) {
	for _, p := range []string{"- [ ]", "- [x]", "- [X]", "* [ ]", "* [x]", "- ", "* "} {
		if s, ok := strings.CutPrefix(t, p); ok {
			return strings.TrimSpace(s), true
		}
	}
	if i := strings.Index(t, ". "); i > 0 && i <= 3 && strings.Trim(t[:i], "0123456789") == "" {
		return strings.TrimSpace(t[i+2:]), true
	}
	return "", false
}

// ReplaceSection returns md with the body of its "## title" section (as
// Section reads it) replaced by body, or the section added at the end when
// md has none.
func ReplaceSection(md, title, body string) string {
	lines := strings.Split(md, "\n")
	start, end := -1, len(lines)
	for i, ln := range lines {
		if h, ok := strings.CutPrefix(strings.TrimSpace(ln), "## "); ok {
			if start >= 0 {
				end = i
				break
			}
			if strings.EqualFold(strings.TrimSpace(h), title) {
				start = i
			}
		}
	}
	if start < 0 {
		return strings.TrimRight(md, "\n") + "\n\n## " + title + "\n" + body + "\n"
	}
	out := append(slices.Clone(lines[:start+1]), body)
	if end == len(lines) {
		return strings.Join(out, "\n") + "\n"
	}
	return strings.Join(append(append(out, ""), lines[end:]...), "\n")
}

// Section returns the body of a markdown "## title" section, "" if absent.
func Section(md, title string) string {
	var out []string
	in := false
	for _, ln := range strings.Split(md, "\n") {
		if h, ok := strings.CutPrefix(strings.TrimSpace(ln), "## "); ok {
			if in {
				break
			}
			in = strings.EqualFold(strings.TrimSpace(h), title)
			continue
		}
		if in {
			out = append(out, ln)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
