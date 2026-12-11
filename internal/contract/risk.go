package contract

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// Risks are names from beadtype.Risks, as an agent lists them.
type Risks []string

// RiskName is one name from beadtype.Risks.
type RiskName string

// JSONSchema lists the risk names with what each means.
func (Risks) JSONSchema() map[string]any {
	var means []string
	for _, r := range beadtype.Risks {
		means = append(means, fmt.Sprintf("%s (%s)", r.Name, r.Means))
	}
	item := RiskName("").JSONSchema()
	item["description"] = strings.Join(means, ", ") + "."
	return map[string]any{"type": "array", "items": item}
}

// JSONSchema allows the risk names.
func (RiskName) JSONSchema() map[string]any {
	var names []string
	for _, r := range beadtype.Risks {
		names = append(names, r.Name)
	}
	return map[string]any{"type": "string", "enum": names}
}

// Covered is a risk the lead need not allow, because the product brief goal
// the bead serves asks for that kind of change in its own words: the lead's
// yes on the brief stands for their yes on the risk. Whoever claims it
// quotes the words, and code holds the quote against the stored brief
// (Goal.Says), so cover is never taken on an agent's word alone.
type Covered struct {
	Risk  RiskName `json:"risk"`
	Quote string   `json:"quote"`
	// Goal is the id of the goal quoted, set when the cover is recorded.
	Goal string `json:"goal,omitempty"`
}

// CoveredRisks are the covered risks an agent claims.
type CoveredRisks []Covered

// JSONSchema states the rule of cover once, for every agent that applies it.
func (CoveredRisks) JSONSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"description": "Risks the change carries that need no yes from the lead, because the product brief goal it serves explicitly asks for that kind of change: each with the goal's own words. Coverage is never inferred: a goal to make something fast does not cover a new dependency or a CI workflow change unless its words say so. A risk the goal's words do not cover is one for the lead. Empty for none, and always empty when it serves no goal.",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"risk":  RiskName("").JSONSchema(),
				"quote": map[string]any{"type": "string", "minLength": 1, "description": "The words of the goal, or of its done line, that explicitly ask for this kind of change, copied exactly: two whole words or more. Never words that only imply it."},
			},
			"required":             []string{"risk", "quote"},
			"additionalProperties": false,
		},
	}
}

// Says reports whether quote is a run of two or more whole words of the
// goal's own words: its goal or its done line, whatever the case, spacing
// and commas or periods after each word.
func (g Goal) Says(quote string) bool {
	q, n := phrase(quote)
	if n < 2 {
		return false
	}
	goal, _ := phrase(g.Goal)
	done, _ := phrase(g.Done)
	return strings.Contains(" "+goal+" ", " "+q+" ") || strings.Contains(" "+done+" ", " "+q+" ")
}

// phrase is s as words, each without the commas and periods that end it in
// a sentence, so a quote matches the goal's words where a sentence puts one
// after them. Other punctuation stays part of the word, and a token of
// only punctuation, such as an ellipsis or a dash, stays as it is between
// the words around it. n counts the tokens with a letter or a digit.
func phrase(s string) (p string, n int) {
	var out []string
	for _, w := range strings.Fields(words(s)) {
		if t := strings.TrimRight(w, ",."); t != "" {
			w = t
		}
		if strings.IndexFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0 {
			n++
		}
		out = append(out, w)
	}
	return strings.Join(out, " "), n
}

// words is s in lower case with single spaces, and without the quotation
// marks an agent may have put around it.
func words(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.Trim(strings.TrimSpace(s), "\"'“”‘’"))), " ")
}

// Goal returns the brief's goal id, nil when it has none.
func (b Brief) Goal(id string) *Goal {
	for i := range b.Goals {
		if b.Goals[i].ID == id {
			return &b.Goals[i]
		}
	}
	return nil
}

// CheckCovered says what is wrong with the risks covered claims for a
// change that serves goal g (nil for none), one line each; none when every
// claim holds. lead are the risks named for the lead to allow, which no
// claim may repeat.
func CheckCovered(g *Goal, lead []string, covered []Covered) []string {
	var errs []string
	seen := map[RiskName]bool{}
	for i, c := range covered {
		at := fmt.Sprintf("/covered/%d", i)
		switch {
		case g == nil:
			addf(&errs, "%s: it serves no goal of the product brief, so no goal covers %s: the lead must allow it", at, c.Risk)
		case seen[c.Risk]:
			addf(&errs, "%s/risk: %s is covered twice", at, c.Risk)
		case slices.Contains(lead, string(c.Risk)):
			addf(&errs, "%s/risk: %s is in risks too; name it once, in risks unless the goal's words cover it", at, c.Risk)
		case !g.Says(c.Quote):
			addf(&errs, "%s/quote: %q is not in goal %s or its done line as two or more whole words; quote the goal's words exactly, or take %s out of covered: the lead must allow it", at, c.Quote, g.ID, c.Risk)
		}
		seen[c.Risk] = true
	}
	return errs
}

// Recorded is covered as recorded for a bead serving goal: each names it.
func Recorded(goal string, covered []Covered) []Covered {
	var out []Covered
	for _, c := range covered {
		c.Goal = goal
		out = append(out, c)
	}
	return out
}

// CoveredLabels are the bead labels for covered risks: each risk's own, and
// the one that marks it covered.
func CoveredLabels(covered []Covered) []string {
	var out []string
	for _, c := range covered {
		out = append(out, beadtype.RiskLabel(string(c.Risk)), beadtype.CoveredLabel(string(c.Risk)))
	}
	return out
}

// CoveredLines renders covered risks for people, one line each: the risk in
// the lead's words, the goal and the words quoted.
func CoveredLines(covered []Covered) []string {
	var out []string
	for _, c := range covered {
		w := string(c.Risk)
		for _, r := range beadtype.Risks {
			if r.Name == w {
				w = r.Words
			}
		}
		out = append(out, fmt.Sprintf("it %s: covered by goal `%s`, which says %q", w, c.Goal, strings.TrimSpace(c.Quote)))
	}
	return out
}
