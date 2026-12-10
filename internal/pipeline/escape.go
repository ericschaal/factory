package pipeline

import (
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
)

// Merged is a PR the factory merged, and the commit it merged as.
type Merged struct{ Commit, PR string }

// MergedPRs are the factory's own merge records in a repo's event log: its
// pr.merged events that name the merge commit, once per commit.
func MergedPRs(evs []events.Event) []Merged {
	var out []Merged
	seen := map[string]bool{}
	for _, e := range evs {
		if e.Event != events.PRMerged || e.Detail == "" || e.Link == "" || seen[e.Detail] {
			continue
		}
		seen[e.Detail] = true
		out = append(out, Merged{Commit: strings.ToLower(e.Detail), PR: e.Link})
	}
	return out
}

// minCommit is the shortest sha prefix Trace accepts, git's default
// abbreviation.
const minCommit = 7

// Trace notes on sp, a bead about to be filed, the PR the factory merged
// that let it through, when sp is a bug and commit names that PR's merge
// commit in ms: the full sha or a prefix of at least minCommit that matches
// exactly one. It returns that merge, or nil: an agent's guess at a commit
// the factory did not merge, made by hand or unknown, is no escape.
func Trace(sp *beadtype.Spec, commit string, ms []Merged) *Merged {
	commit = strings.ToLower(strings.TrimSpace(commit))
	if sp.Type != "bug" || len(commit) < minCommit {
		return nil
	}
	var found *Merged
	for i := range ms {
		if strings.HasPrefix(ms[i].Commit, commit) {
			if found != nil {
				return nil
			}
			found = &ms[i]
		}
	}
	if found != nil {
		sp.Description += "\n\nEscaped from " + found.PR + ", merged as " + found.Commit + "."
	}
	return found
}

// EscapeEvent is the event that records bead id, filed as title, as an
// escape from m.
func EscapeEvent(id, title string, m Merged) events.Event {
	return events.Event{Bead: id, Title: title, Event: events.BugEscaped, Detail: m.Commit, Link: m.PR}
}
