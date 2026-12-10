// Package contract is what the dispatcher and an agent run exchange. The
// dispatcher gathers the facts a run needs into an input and writes it out as
// a brief; the run returns a result that must match the result type's JSON
// Schema (package schema, from these Go types) and then the checks here,
// which hold it against the input. A result that fails either goes back to
// the same session with the errors, so the agent can repair it.
//
// Agents never write bd, git refs or GitHub themselves: the dispatcher applies
// a valid result.
package contract

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Agent run modes: an implement run is new or changes, a review run review.
const (
	ModeNew     = "new"
	ModeChanges = "changes"
	ModeReview  = "review"
)

// Question is an escalation to the team lead, asked as an engineer asks a
// lead: the path the agent recommends, which the lead takes with one OK, and
// the decision behind it, for when the lead asks to hear more.
type Question struct {
	ID       string   `json:"id,omitempty" schema:"-"`
	Proposal string   `json:"proposal" min:"1" max:"240" desc:"What you will do if the lead says OK, and what it achieves, in at most two short plain sentences: \"I'll do X so that Y.\" No names from the code or its tooling of any kind, and no commits: say what the thing does instead, since the lead reads it on a phone without the code. Do not end with \"OK?\"."`
	Ask      string   `json:"ask" min:"1" desc:"For a lead who asks for more: the decision and why it needs them, in a sentence or two."`
	Options  []Option `json:"options" min:"2" max:"3" desc:"Two or three paths, in order, one of them the proposal; they are lettered A, B, C for you."`
	Pick     string   `json:"pick" enum:"A,B,C" desc:"The option the proposal takes."`
	Why      string   `json:"why" min:"1" desc:"Why you pick it, in one sentence."`
}

// Option is one answer to a question.
type Option struct {
	Choice      string `json:"choice" min:"1" desc:"What to do, without a letter."`
	Consequence string `json:"consequence" min:"1" desc:"What follows from it."`
	// Lead is what the option asks the lead to do before the bead can go on:
	// "" for none (the choice is the whole answer), LeadActs or LeadTakes.
	Lead string `json:"lead,omitempty" schema:"-"`
	// Grant is a label the factory adds to the bead when the lead picks
	// this option, so the answer needs nothing else from them.
	Grant string `json:"grant,omitempty" schema:"-"`
	// Grants are more labels to add the same way.
	Grants []string `json:"grants,omitempty" schema:"-"`
	// To is the stage picking the option moves the bead to, from the stage it
	// waits at; "" keeps it there, for its agent to take the answer.
	To string `json:"to,omitempty" schema:"-"`
	// Then is what picking the option does without sending the bead back to
	// an agent: ThenPark sets a Backlog bead aside (planner only), ThenClose
	// closes the bead (planner, or an implementer when nothing is left to
	// build). "" sends the answer on as usual.
	Then string `json:"then,omitempty" enum:"park,close" desc:"On a planner's question: park sets the bead aside, close closes it. On an implement escalation: close only, when nothing is left to build and closing the bead is one of the lead's options (use outcome already-done instead when the base branch already does what the bead asks). Leave it out otherwise."`
}

// What picking an option with Option.Then does.
const (
	ThenPark  = "park"
	ThenClose = "close"
)

// What an option asks of the lead (Option.Lead).
const (
	// LeadActs: the lead does something first, then answers again.
	LeadActs = "acts"
	// LeadTakes: the lead takes the bead over and moves it on by hand.
	LeadTakes = "takes"
)

// Text renders the whole question in plain text, for a record or a message
// with no buttons.
func (q Question) Text() string {
	var b strings.Builder
	for _, s := range []string{q.Proposal, q.Ask} {
		if s = oneLine(s); s != "" {
			b.WriteString(s + "\n\n")
		}
	}
	b.WriteString(q.OptionsText())
	return b.String()
}

// OptionsText renders the lettered options and the pick, one per line.
func (q Question) OptionsText() string {
	var b strings.Builder
	for i, o := range q.Options {
		fmt.Fprintf(&b, "%c) %s", 'A'+i, oneLine(o.Choice))
		if c := oneLine(o.Consequence); c != "" {
			fmt.Fprintf(&b, ": %s", c)
		}
		b.WriteString("\n")
	}
	if q.Pick != "" {
		fmt.Fprintf(&b, "Recommended: %s, because %s\n", q.Pick, oneLine(q.Why))
	}
	return b.String()
}

// Choice is the option with the given letter, or false.
func (q Question) Choice(letter string) (Option, bool) {
	if len(letter) != 1 || letter[0] < 'A' || int(letter[0]-'A') >= len(q.Options) {
		return Option{}, false
	}
	return q.Options[letter[0]-'A'], true
}

// codeWords are words a lead without the code would not follow: code
// spans, file names, function calls, camelCase or snake_case identifiers,
// and (with hexWord) commit shas.
var codeWords = regexp.MustCompile("`" + `|\b\w+\.(go|rs|ts|tsx|js|py|md|toml|json|ya?ml|sh)\b|\b\w+\(\)|\b[a-z]+[A-Z]\w*\b|\b[A-Za-z]+_\w+\b`)

// hexWord is a commit sha when it has a digit.
var hexWord = regexp.MustCompile(`\b[0-9a-f]{7,64}\b`)

// check checks q; allow is the set of Option.Then values the caller permits.
func (q Question) check(path string, allow []string, errs *[]string) {
	then := map[string]bool{}
	for i, o := range q.Options {
		switch {
		case o.Then == "":
		case o.Then != ThenPark && o.Then != ThenClose:
			*errs = append(*errs, fmt.Sprintf("%s/options/%d/then: %q is neither park nor close", path, i, o.Then))
		case !slices.Contains(allow, o.Then):
			if o.Then == ThenPark {
				*errs = append(*errs, fmt.Sprintf("%s/options/%d/then: only the planner's questions park a bead", path, i))
			} else {
				*errs = append(*errs, fmt.Sprintf("%s/options/%d/then: only the planner's questions and implement escalations close a bead", path, i))
			}
		case then[o.Then]:
			*errs = append(*errs, fmt.Sprintf("%s/options/%d/then: another option already does %s; leave then out on options that do not", path, i, o.Then))
		}
		then[o.Then] = true
	}
	if _, ok := q.Choice(q.Pick); len(q.Pick) == 1 && !ok {
		*errs = append(*errs, fmt.Sprintf("%s/pick: %s is not one of the %d options", path, q.Pick, len(q.Options)))
	}
	w := codeWords.FindString(q.Proposal)
	for _, h := range hexWord.FindAllString(q.Proposal, -1) {
		if w == "" && strings.ContainsAny(h, "0123456789") {
			w = h
		}
	}
	if w != "" {
		*errs = append(*errs, fmt.Sprintf("%s/proposal: %q reads as code; say it in plain words and keep code names for ask and options", path, w))
	}
}

// Followup is work that does not block the change, named by the merge
// verdict. The dispatcher files it as a bead after the merge: a bug open,
// an improvement deferred until the lead or a planning pass promotes it.
// Older records may carry task, feature or chore; those file as
// improvements.
type Followup struct {
	Title    string `json:"title" min:"1" desc:"Says the change, not the area."`
	Type     string `json:"type" enum:"bug,improvement" desc:"bug: a defect this PR leaves in place. improvement: worthwhile work that is not a defect."`
	Priority int    `json:"priority" min:"0" max:"4" desc:"0 main or the factory is broken; 1 breaks work people rely on now, with no way around it; 2 costs something now, with a way around it; 3 worth doing (cleanup, small improvements); 4 nice to have, someday."`
	Why      string `json:"why" min:"1" desc:"A bug: the input or state and the wrong result, checked at the head. An improvement: who gains what."`
	Commit   string `json:"commit,omitempty" pattern:"^([0-9a-f]{7,40})?$" desc:"Optional, a bug only, and only when you traced it: the sha of the base branch commit that introduced it, as git blame --first-parent shows. Leave it out when you did not trace it."`
}

// MaxImprovements is how many improvements one review may name: the
// reviewer ranks, as a person does before filing a ticket. Bugs are not
// limited.
const MaxImprovements = 2

// Bug reports whether the follow-up is a defect, filed open.
func (f Followup) Bug() bool { return f.Type == "bug" }

func checkFollowups(fs []Followup, errs *[]string) {
	seen := map[string]bool{}
	improvements := 0
	for i, f := range fs {
		if !f.Bug() {
			improvements++
		}
		k := strings.ToLower(strings.TrimSpace(f.Title))
		if seen[k] {
			*errs = append(*errs, fmt.Sprintf("/followups/%d/title: %q is listed twice", i, f.Title))
		}
		seen[k] = true
	}
	if improvements > MaxImprovements {
		*errs = append(*errs, fmt.Sprintf("/followups: %d improvements; name at most %d, the ones that matter most, and put the rest in notes", improvements, MaxImprovements))
	}
}

// limitLine is a brief's line on the run's time limit d and what happens
// to a run that reaches it, so the run can plan its work around it; "" for
// no limit.
func limitLine(d time.Duration, past string) string {
	if d <= 0 {
		return ""
	}
	limit := d.String()
	if d >= time.Minute {
		limit = fmt.Sprintf("%d minutes", int(d.Round(time.Minute).Minutes()))
	}
	return fmt.Sprintf("Time limit: %s of run time. %s\n", limit, past)
}

// Problem is what every result may carry about the run itself, apart from
// its work: something in the run's environment or brief that looked broken.
// The dispatcher logs it for the retro.
type Problem struct {
	Problem string `json:"problem,omitempty" desc:"Only when something about the run itself looked broken: a tool or command that failed or returned nothing when it should not have, a missing file, a credential that did not work, a brief that contradicts the repo. Name what was broken and how you saw it, in a line or two, never a secret or file contents. Nobody answers it during the run; it goes to the factory's own process review. Leave it out otherwise."`
}

// addf adds one error to a check's errors.
func addf(errs *[]string, format string, a ...any) {
	*errs = append(*errs, fmt.Sprintf(format, a...))
}

// joinErrs is a check's errors as one error, one per line; nil if none.
func joinErrs(errs []string) error {
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
