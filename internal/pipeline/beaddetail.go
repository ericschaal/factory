package pipeline

import (
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// BoardQuestion is the question a waiting bead asks the lead, with its
// options lettered as Choose reads them.
type BoardQuestion struct {
	ID       string        `json:"id"`
	Ask      string        `json:"ask"`
	Proposal string        `json:"proposal"`
	Why      string        `json:"why"`
	Pick     string        `json:"pick"`
	Options  []BoardOption `json:"options"`
}

// BoardOption is one answer to a BoardQuestion.
type BoardOption struct {
	Letter      string `json:"letter"`
	Choice      string `json:"choice"`
	Consequence string `json:"consequence"`
	// Waits: the lead acts first, so the bead keeps waiting for them.
	Waits bool `json:"waits,omitempty"`
	// Then: picking it sets the bead for later or closes it
	// (contract.ThenPark, contract.ThenClose) rather than sending it back to an agent.
	Then string `json:"then,omitempty"`
}

// Entry is one line of a bead's history: an event or a comment.
type Entry struct {
	Time   time.Time `json:"time"`
	Who    string    `json:"who,omitempty"`
	What   string    `json:"what"`
	Detail string    `json:"detail,omitempty"`
	Link   string    `json:"link,omitempty"`
}

// BeadDetail is one bead in full, as the board's panel shows it.
type BeadDetail struct {
	Runs []UsageRun `json:"runs,omitempty"`
	BoardBead
	Description string `json:"description,omitempty"`
	Acceptance  string `json:"acceptance,omitempty"`
	Design      string `json:"design,omitempty"`
	Parent      *Ref   `json:"parent,omitempty"`
	Children    []Ref  `json:"children,omitempty"`
	// Planning are the planner's questions, and Answers what the lead last
	// sent it, kept while the planner has not replanned with it.
	Planning []BoardQuestion `json:"planning,omitempty"`
	Answers  string          `json:"answers,omitempty"`
	// NotReplannable is why the lead cannot send the planner answers now,
	// "" when they can.
	NotReplannable string `json:"notReplannable,omitempty"`
	// LastRound: the planner has asked as many rounds as it may, so only an
	// answer that sets the bead for later or closes it goes through
	// (PlanSend).
	LastRound bool `json:"lastRound,omitempty"`
	// PlannerSince is when the planner started on the lead's answers, zero
	// while they wait for a run slot (PlannerSince).
	PlannerSince time.Time `json:"plannerSince,omitzero"`
	// Hash is the bead as the panel shows it, for a replan sent from it.
	Hash    string  `json:"hash,omitempty"`
	History []Entry `json:"history,omitempty"`
}

// Detail is b in full in column col at now, with its state s; dropFailed says
// a drop of it failed, and title names the other beads it refers to.
func Detail(b *beadtype.Bead, col string, s State, dropFailed bool, now time.Time, title func(id string) string) BeadDetail {
	d := BeadDetail{BoardBead: boardWith(b, col, s, true, dropFailed, now), Description: b.Description, Acceptance: b.AcceptanceCriteria,
		Design: b.Design}
	d.PR = s.PR
	if b.Parent != "" {
		d.Parent = &Ref{ID: b.Parent, Title: title(b.Parent)}
	}
	if col == ColNeedsYou {
		d.Hash = d.Seen
	}
	if unstaged(b, col) {
		for _, q := range s.Planning {
			d.Planning = append(d.Planning, boardQuestion(q))
		}
		d.Answers, d.Hash, d.LastRound = s.Answer, Hash(b), len(s.Planning) > 0 && s.lastPlanRound()
	}
	if err := Replannable(b); err != nil {
		d.NotReplannable = err.Error()
	}
	return d
}

// DetailParent resolves the title of parentID for a bead panel from seen,
// then open, then a fetched parent bead. resolved is false only when parentID
// is non-empty, neither seen nor open resolves it, and fetched is nil.
func DetailParent(parentID string, seen *BoardBead, open []beadtype.Bead, fetched *beadtype.Bead) (title string, resolved bool) {
	if parentID == "" {
		return "", true
	}
	if seen != nil && seen.Parent == parentID && seen.Epic != "" {
		return seen.Epic, true
	}
	if i := slices.IndexFunc(open, func(o beadtype.Bead) bool { return o.ID == parentID }); i >= 0 {
		return open[i].Title, true
	}
	if fetched == nil {
		return "", false
	}
	if builtinStatus(fetched.Status) {
		return fetched.Title, true
	}
	return "", true
}

// DetailChildren returns refs for children in bd's built-in statuses,
// preserving their input order.
func DetailChildren(kids []beadtype.Bead) []Ref {
	var children []Ref
	for _, o := range kids {
		if !builtinStatus(o.Status) {
			continue
		}
		children = append(children, Ref{ID: o.ID, Title: o.Title})
	}
	return children
}

// DetailColumn is bead b's column in the bead panel, falling back to Done when
// Column omits it from the board.
func DetailColumn(b *beadtype.Bead, s State, dropFailed bool, now time.Time) string {
	if col := Column(b, s, dropFailed, now); col != "" {
		return col
	}
	return ColDone
}

func builtinStatus(status string) bool {
	switch status {
	case beadtype.StatusOpen, beadtype.StatusInProgress, beadtype.StatusBlocked, beadtype.StatusDeferred, beadtype.StatusClosed:
		return true
	}
	return false
}

func boardQuestion(q contract.Question) BoardQuestion {
	bq := BoardQuestion{Ask: q.Ask, Proposal: q.Proposal, Why: q.Why, Pick: q.Pick}
	for i, o := range q.Options {
		bq.Options = append(bq.Options, BoardOption{Letter: string(rune('A' + i)), Choice: o.Choice,
			Consequence: o.Consequence, Waits: o.Lead == contract.LeadActs, Then: o.Then})
	}
	return bq
}

// said is an event in the lead's words.
var said = map[string]string{
	events.BeadFiled: "Filed", events.BeadSelected: "You queued it", events.BeadQueued: "Joined the queue", events.QueueAsked: "You queued it, to join once shaped", events.BeadApproved: "You approved its risks", events.BeadLeveled: "Priority computed", events.BeadUncovered: "Its goal no longer covers a risk", events.RunStarted: "A run started",
	events.RunEnded: "The run ended", events.BranchPushed: "Pushed its branch", events.PROpened: "Opened a PR",
	events.CIPassed: "CI passed", events.CIFailed: "CI failed", events.CIPending: "CI running", events.CIRerun: "CI ran again",
	events.CIRestart: "CI restarted", events.CINone: "No CI checks", events.CIWaiting: "CI waits for your approval", events.ReviewVerdict: "Reviewed",
	events.ReviewStale: "The review is out of date", events.PRConflict: "The PR conflicts", events.PRUpdated: "Updated the PR",
	events.PRMissing: "The PR is missing", events.PRMerged: "Merged", events.BeadClosed: "Closed", events.Escalated: "Asked you",
	events.Answered: "You answered", events.AnswerVoided: "Your answer was withdrawn",
	events.HandedUp: "Handed up to the advanced models", events.BeadReshaped: "Sent back to Shaping", events.BeadRespecced: "Its spec changed: back to Shaping", events.RunRetried: "Ran again",
	events.RunCrashed: "The run crashed", events.ReadyToMerge: "Ready to merge", events.MergeQueued: "Queued to merge",
	events.MergePending: "Merging", events.MergeRefused: "The merge was refused", events.MergeStuck: "The merge is stuck",
	events.MergeHeld: "Merges held", events.StateUnreadable: "Its state could not be read", events.DropRequested: "You asked to drop it",
	events.DropFailed: "Dropping failed", events.BeadUnreadied: "No longer ready", events.RefineStarted: "Refinement started",
	events.RefineMove: "Refined", events.RefineEnded: "Refinement ended", events.RefineNotes: "Refinement notes",
	events.ReplanAsked: "Sent to the planner", events.ReplanStarted: "The planner started", events.BeadParked: "Not now",
	events.ReplanEnded: "The planner ended", events.RunProblem: "The run reported a problem",
	events.BugEscaped: "Traced to a merged PR",
}

// History is a bead's events, in the lead's words, and its comments, newest
// first. An event that only repeats a comment written with it, as an
// answer's does, is left out.
func History(evs, comments []Entry) []Entry {
	out := slices.Clone(comments)
	for _, e := range evs {
		if !slices.ContainsFunc(comments, func(c Entry) bool {
			return e.Detail != "" && strings.HasPrefix(strings.Join(strings.Fields(c.Detail), " "), strings.TrimSuffix(e.Detail, "…")) &&
				c.Time.Sub(e.Time).Abs() < time.Minute
		}) {
			if w, ok := said[e.What]; ok {
				e.What = w
			}
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b Entry) int { return b.Time.Compare(a.Time) })
	return out
}
