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
	"strings"
)

// Question is an escalation to the team lead: one decision, two or three
// options, and the agent's pick.
type Question struct {
	Ask     string   `json:"ask" min:"1" desc:"The decision needed, in one sentence, for a busy lead who has not read the code today."`
	Options []Option `json:"options" min:"2" max:"3" desc:"Two or three options, in order; they are lettered A, B, C for you."`
	Pick    string   `json:"pick" enum:"A,B,C" desc:"The option you recommend."`
	Why     string   `json:"why" min:"1" desc:"Why you pick it, in one sentence."`
}

// Option is one answer to a question.
type Option struct {
	Choice      string `json:"choice" min:"1" desc:"What to do, without a letter."`
	Consequence string `json:"consequence" min:"1" desc:"What follows from it."`
}

// Text renders the question in the run contract's question block, which the
// notifier shows the lead and reads the option letters from.
func (q Question) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "question: %s\noptions:\n", oneLine(q.Ask))
	for i, o := range q.Options {
		if c := oneLine(o.Consequence); c != "" {
			fmt.Fprintf(&b, "  %c) %s: %s\n", 'A'+i, oneLine(o.Choice), c)
		} else {
			fmt.Fprintf(&b, "  %c) %s\n", 'A'+i, oneLine(o.Choice))
		}
	}
	fmt.Fprintf(&b, "pick: %s, because %s", q.Pick, oneLine(q.Why))
	return b.String()
}

func (q Question) check(path string, errs *[]string) {
	if len(q.Pick) == 1 && int(q.Pick[0]-'A') >= len(q.Options) {
		*errs = append(*errs, fmt.Sprintf("%s/pick: %s is not one of the %d options", path, q.Pick, len(q.Options)))
	}
}

// NewQuestion builds a question from the dispatcher's own wording: each
// option is "choice: consequence", and pick is "A, because why".
func NewQuestion(ask string, pick string, options ...string) *Question {
	q := &Question{Ask: ask}
	for _, o := range options {
		c, cons, _ := strings.Cut(o, ": ")
		q.Options = append(q.Options, Option{Choice: c, Consequence: cons})
	}
	q.Pick, q.Why, _ = strings.Cut(pick, ", because ")
	return q
}

// Followup is worthwhile work that does not block the change. The dispatcher
// files it as a bead after the merge.
type Followup struct {
	Title    string `json:"title" min:"1" desc:"Says the change, not the area."`
	Type     string `json:"type" enum:"bug,task,feature,chore"`
	Priority int    `json:"priority" min:"0" max:"4" desc:"0 urgent to 4 someday."`
	Why      string `json:"why" min:"1" desc:"One line on why it matters."`
}

func checkFollowups(fs []Followup, errs *[]string) {
	seen := map[string]bool{}
	for i, f := range fs {
		k := strings.ToLower(strings.TrimSpace(f.Title))
		if seen[k] {
			*errs = append(*errs, fmt.Sprintf("/followups/%d/title: %q is listed twice", i, f.Title))
		}
		seen[k] = true
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
