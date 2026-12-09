package pipeline

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// The board's columns, in order: a bead waits in the Backlog until the lead
// selects it, then the factory builds it, and it is Done. The stage it is
// at while building is its signal (Signal).
const (
	ColBacklog  = "backlog"
	ColSelected = "selected"
	ColBuilding = "building"
	ColDone     = "done"
)

// Columns are the board's columns in order.
var Columns = []string{ColBacklog, ColSelected, ColBuilding, ColDone}

// DoneFor is how long a closed bead stays in Done.
const DoneFor = 7 * 24 * time.Hour

// Column is the board column bead b shows in, "" for none: epics are only
// names on their beads, and a bead closed longer than DoneFor has left the
// board. A selected bead nobody has taken yet waits in Selected; once a run
// takes it, it is Building until it closes.
func Column(b *beadtype.Bead, now time.Time) string {
	switch {
	case b.Type == "epic":
		return ""
	case b.Status == beadtype.StatusClosed:
		if now.Sub(b.UpdatedAt) > DoneFor {
			return ""
		}
		return ColDone
	}
	switch b.Stage() {
	case "":
		return ColBacklog
	case beadtype.StageImplement:
		if b.Assignee == "" {
			return ColSelected
		}
		return ColBuilding
	case beadtype.StageChanges, beadtype.StageCI, beadtype.StageReview, beadtype.StageMerge:
		return ColBuilding
	}
	return ""
}

// ErrStale refuses the lead's select of a bead that changed since they saw
// it (Seen).
var ErrStale = errors.New("it changed since you saw it")

// BoardBead is a bead as the board shows it.
type BoardBead struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Type     string   `json:"type"`
	Priority int      `json:"priority"`
	Size     string   `json:"size,omitempty"`
	Column   string   `json:"column"`
	Risks    []string `json:"risks,omitempty"` // the lead's words for the risks it names
	// ToApprove are the lead's words for the risks it names that they have
	// not approved yet.
	ToApprove []string `json:"toApprove,omitempty"`
	Waiting   bool     `json:"waiting,omitempty"`  // it waits for the lead's answer
	Dropping  bool     `json:"dropping,omitempty"` // the lead asked to drop it
	// DropFailed: a drop of it failed, and it is still being dropped.
	DropFailed bool   `json:"dropFailed,omitempty"`
	Holder     string `json:"holder,omitempty"` // the run or person holding it
	Ready      bool   `json:"ready,omitempty"`  // the planner judged it ready
	// Shaped: refinement made it ready too, so it joins the queue by itself
	// unless it names a risk.
	Shaped bool   `json:"shaped,omitempty"`
	Parent string `json:"parent,omitempty"` // its epic
	Epic   string `json:"epic,omitempty"`   // its epic's title
	// Questions counts the planner's questions waiting for the lead.
	// Replanning: the planner is replanning it with the lead's answers;
	// ReplanFailed is why the latest replan failed.
	Questions    int    `json:"questions,omitempty"`
	Replanning   bool   `json:"replanning,omitempty"`
	ReplanFailed string `json:"replanFailed,omitempty"`
	// Owner is whose turn a Backlog bead is (Owner).
	Owner string `json:"owner,omitempty"`
	// Signal is the one thing the board says about it, and Needs that it
	// waits on the lead: those go first, and only those stand out.
	Signal string `json:"signal,omitempty"`
	Tone   string `json:"tone,omitempty"`
	Needs  bool   `json:"needs,omitempty"`
	// Created is when it was filed, to break ties when ranking selectable beads.
	Created time.Time `json:"-"`
	// Updated is when it last changed, to show the latest Done first.
	Updated time.Time `json:"updated"`
	// Selectable: the lead may select it now. Seen is its content as the
	// board showed it; a select or guarded drop with another Seen is refused.
	// NotWhy says why a ready bead cannot be selected.
	Selectable bool   `json:"selectable,omitempty"`
	Seen       string `json:"seen,omitempty"`
	NotWhy     string `json:"notWhy,omitempty"`
	// StaleParked: a parked Backlog bead untouched for StaleParkedFor.
	StaleParked bool `json:"staleParked,omitempty"`
	// WaitsOn are the open beads this bead waits on (blocks links), and Unlocks
	// are the open beads waiting on it.
	WaitsOn []Ref `json:"waitsOn,omitempty"`
	Unlocks []Ref `json:"unlocks,omitempty"`
	// Rank is a selectable Backlog bead's order (1 is next to select); Next is
	// true for the top-ranked one.
	Rank int  `json:"rank,omitempty"`
	Next bool `json:"next,omitempty"`
}

// Signal tones.
const (
	ToneAct   = "act"   // the lead can move it on: it is ready
	ToneAsk   = "ask"   // a question for the lead
	ToneAlarm = "alarm" // it waits on the lead because something went wrong
	ToneQuiet = "quiet" // the factory is on it
)

// Signal is the one thing the board says about bead b, shown as v: what
// waits on the lead first, then what the factory is doing with it. needs
// is whether it waits on the lead.
func Signal(b *beadtype.Bead, v BoardBead) (signal, tone string, needs bool) {
	switch {
	case v.Column == ColDone:
		return "", "", false
	case v.Dropping && v.DropFailed:
		return "Drop failed", ToneAlarm, true
	case v.Dropping:
		return "Dropping", ToneQuiet, false
	case v.Waiting:
		return "Answer needed", ToneAlarm, true
	case v.ReplanFailed != "":
		return "Replan failed", ToneAlarm, true
	case v.Replanning:
		return "With the planner", ToneQuiet, false
	case v.Questions == 1:
		return "1 question", ToneAsk, true
	case v.Questions > 1:
		return fmt.Sprintf("%d questions", v.Questions), ToneAsk, true
	case v.Selectable && !v.Shaped:
		return "Being shaped", ToneQuiet, false
	case v.Selectable && len(v.ToApprove) == 1:
		return "Ready · 1 risk", ToneAct, true
	case v.Selectable && len(v.ToApprove) > 1:
		return fmt.Sprintf("Ready · %d risks", len(v.ToApprove)), ToneAct, true
	case v.Selectable:
		return "Joins the queue", ToneQuiet, false
	case v.StaleParked:
		return "Parked · 2+ weeks", ToneQuiet, false
	case v.Owner == OwnerParked:
		return "Parked", ToneQuiet, false
	case v.Owner == OwnerLead && v.Column == ColBacklog:
		return "Not planned", ToneQuiet, false
	}
	switch b.Stage() {
	case beadtype.StageImplement:
		if b.Assignee != "" {
			return "Implementing", ToneQuiet, false
		}
	case beadtype.StageChanges:
		return "Making changes", ToneQuiet, false
	case beadtype.StageCI:
		return "In CI", ToneQuiet, false
	case beadtype.StageReview:
		return "In review", ToneQuiet, false
	case beadtype.StageMerge:
		return "Merging", ToneQuiet, false
	}
	return "", "", false
}

// Board is b as the board shows it in column col at now. b must be the bead as
// bd show returns it when it is ready or stale-parked, so that Selectable
// checks the whole bar and Seen is the hash Select and guarded Drop compare.
func Board(b *beadtype.Bead, col string, now time.Time) BoardBead {
	v := BoardBead{ID: b.ID, Title: b.Title, Type: b.Type, Priority: b.Priority, Column: col, Risks: beadtype.RiskWords(b.Labels),
		Waiting: b.Has(beadtype.NeedsHuman), Dropping: b.Has(beadtype.DropRequested), Holder: b.Assignee,
		Ready: b.Has(beadtype.Ready), Shaped: b.Has(beadtype.Ready) && b.Has(Refined), Parent: b.Parent, Created: b.CreatedAt, Updated: b.UpdatedAt}
	v.ToApprove = beadtype.RiskWords(riskLabels(beadtype.Unapproved(b.Labels)))
	for _, l := range b.Labels {
		if size, ok := strings.CutPrefix(l, "size:"); ok {
			v.Size = size
		}
	}
	if col == ColBacklog {
		s, _, err := LoadState(b) // an unreadable state shows no questions
		v.Questions, v.Replanning, v.ReplanFailed, v.Owner = len(s.Planning), b.Has(beadtype.Replan), s.ReplanFailed, Owner(b, s)
		if err == nil && StaleParked(b, s, now) {
			v.StaleParked, v.Seen = true, Hash(b)
		}
	}
	if col == ColBacklog && v.Ready {
		if _, err := Selectable(b); err != nil {
			v.NotWhy = err.Error()
		} else {
			v.Selectable, v.Seen = true, Hash(b)
		}
	}
	v.Signal, v.Tone, v.Needs = Signal(b, v)
	return v
}

// boardLinks builds the open-bead blocks graph from all: for each open
// (non-closed, non-epic) bead, the open beads it waits on and the open beads
// that wait on it.
func boardLinks(all []beadtype.Bead) (open map[string]beadtype.Bead, waitsOn, unlocks map[string][]Ref) {
	open = make(map[string]beadtype.Bead, len(all))
	for _, b := range all {
		if b.Status == beadtype.StatusClosed || b.Type == "epic" {
			continue
		}
		open[b.ID] = b
	}
	waitsOn = map[string][]Ref{}
	unlocks = map[string][]Ref{}
	// A bead being dropped neither waits on nor unlocks anything.
	for _, b := range open {
		if b.Has(beadtype.DropRequested) {
			continue
		}
		seen := map[string]bool{}
		for _, dep := range b.Dependencies {
			if dep.Type != "blocks" || dep.DependsOn == b.Parent || dep.DependsOn == b.ID || seen[dep.DependsOn] {
				continue
			}
			target, ok := open[dep.DependsOn]
			if !ok || target.Has(beadtype.DropRequested) {
				continue
			}
			seen[dep.DependsOn] = true
			waitsOn[b.ID] = append(waitsOn[b.ID], Ref{ID: target.ID, Title: target.Title})
			unlocks[target.ID] = append(unlocks[target.ID], Ref{ID: b.ID, Title: b.Title})
		}
	}
	cmpRef := func(a, b Ref) int {
		ba, bb := open[a.ID], open[b.ID]
		return cmp.Or(
			cmp.Compare(ba.Priority, bb.Priority),
			ba.CreatedAt.Compare(bb.CreatedAt),
			cmp.Compare(a.ID, b.ID),
		)
	}
	for id := range waitsOn {
		slices.SortFunc(waitsOn[id], cmpRef)
	}
	for id := range unlocks {
		slices.SortFunc(unlocks[id], cmpRef)
	}
	return open, waitsOn, unlocks
}

// BeadLinks returns the open beads id waits on and the open beads that wait on
// it, from the blocks links among open beads in all.
func BeadLinks(id string, all []beadtype.Bead) (waitsOn, unlocks []Ref) {
	_, w, u := boardLinks(all)
	return w[id], u[id]
}

// BoardDeps fills each open bead's WaitsOn and Unlocks from the blocks links
// among open beads in all, and ranks the selectable Backlog beads using
// RankBoard.
func BoardDeps(board []BoardBead, all []beadtype.Bead) []BoardBead {
	res := slices.Clone(board)
	open, waitsOn, unlocks := boardLinks(all)
	for i := range res {
		res[i].WaitsOn = waitsOn[res[i].ID]
		res[i].Unlocks = unlocks[res[i].ID]
		if res[i].Created.IsZero() {
			res[i].Created = open[res[i].ID].CreatedAt
		}
	}
	return RankBoard([][]BoardBead{res})[0]
}

func compareSelectable(a, b BoardBead) int {
	blocked := func(x BoardBead) int {
		if len(x.WaitsOn) > 0 {
			return 1
		}
		return 0
	}
	return cmp.Or(
		cmp.Compare(blocked(a), blocked(b)),
		cmp.Compare(a.Priority, b.Priority),
		cmp.Compare(len(b.Unlocks), len(a.Unlocks)),
		a.Created.Compare(b.Created),
		cmp.Compare(a.ID, b.ID),
	)
}

// RankBoard ranks selectable Backlog beads across every repo on the board:
// unblocked first, then lower priority number, then more open beads waiting on
// it, then oldest (Created). It sets a board-wide Rank (1 is next to select)
// and marks the top-ranked bead Next.
func RankBoard(repos [][]BoardBead) [][]BoardBead {
	out := make([][]BoardBead, len(repos))
	type loc struct{ r, i int }
	var selectable []loc
	for r, bs := range repos {
		out[r] = slices.Clone(bs)
		for i := range out[r] {
			out[r][i].Rank = 0
			out[r][i].Next = false
			if out[r][i].Column == ColBacklog && out[r][i].Selectable {
				selectable = append(selectable, loc{r, i})
			}
		}
	}
	slices.SortFunc(selectable, func(a, b loc) int {
		return cmp.Or(
			compareSelectable(out[a.r][a.i], out[b.r][b.i]),
			cmp.Compare(a.r, b.r),
		)
	})
	for pos, at := range selectable {
		out[at.r][at.i].Rank = pos + 1
		out[at.r][at.i].Next = pos == 0
	}
	return out
}

// Ref names another bead.
type Ref struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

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
	// Then: picking it parks or closes the bead (contract.ThenPark,
	// contract.ThenClose) rather than sending it back to an agent.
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
	BoardBead
	Description string         `json:"description,omitempty"`
	Acceptance  string         `json:"acceptance,omitempty"`
	Design      string         `json:"design,omitempty"`
	Parent      *Ref           `json:"parent,omitempty"`
	Children    []Ref          `json:"children,omitempty"`
	PR          string         `json:"pr,omitempty"`
	Question    *BoardQuestion `json:"question,omitempty"`
	// Planning are the planner's questions, and Answers what the lead last
	// sent it, kept while the planner has not replanned with it.
	Planning []BoardQuestion `json:"planning,omitempty"`
	Answers  string          `json:"answers,omitempty"`
	// NotReplannable is why the lead cannot send the planner answers now,
	// "" when they can.
	NotReplannable string `json:"notReplannable,omitempty"`
	// LastRound: the planner has asked as many rounds as it may, so only an
	// answer that parks or closes the bead goes through (PlanSend).
	LastRound bool `json:"lastRound,omitempty"`
	// PlannerSince is when the planner started on the lead's answers, zero
	// while they wait for a run slot (PlannerSince).
	PlannerSince time.Time `json:"plannerSince,omitzero"`
	// Hash is the bead as the panel shows it, for a replan sent from it.
	Hash    string  `json:"hash,omitempty"`
	History []Entry `json:"history,omitempty"`
}

// Detail is b in full in column col at now, with its state s; title names the
// other beads it refers to. The question is there only while the bead waits
// for the lead, so an answer to it is never late.
func Detail(b *beadtype.Bead, col string, s State, now time.Time, title func(id string) string) BeadDetail {
	d := BeadDetail{BoardBead: Board(b, col, now), Description: b.Description, Acceptance: b.AcceptanceCriteria,
		Design: b.Design, PR: s.PR}
	if b.Parent != "" {
		d.Parent = &Ref{ID: b.Parent, Title: title(b.Parent)}
	}
	if q := s.Question; d.Waiting && q != nil && q.Proposal != "" {
		bq := boardQuestion(*q)
		bq.ID = s.QuestionID()
		d.Question = &bq
	}
	if col == ColBacklog {
		for _, q := range s.Planning {
			d.Planning = append(d.Planning, boardQuestion(q))
		}
		d.Answers, d.Hash, d.LastRound = s.Answer, Hash(b), len(s.Planning) > 0 && s.PlanRounds >= contract.MaxPlanRounds
		if err := Replannable(b); err != nil {
			d.NotReplannable = err.Error()
		}
	}
	return d
}

func boardQuestion(q contract.Question) BoardQuestion {
	bq := BoardQuestion{Ask: q.Ask, Proposal: q.Proposal, Why: q.Why, Pick: q.Pick}
	for i, o := range q.Options {
		bq.Options = append(bq.Options, BoardOption{Letter: string(rune('A' + i)), Choice: o.Choice,
			Consequence: o.Consequence, Waits: o.Lead == contract.LeadActs, Then: o.Then})
	}
	return bq
}

// Replannable says why the lead cannot send bead b's planner answers, nil
// when they can: only a Backlog bead nobody holds, and not an epic, which
// is planned through its beads.
func Replannable(b *beadtype.Bead) error {
	switch {
	case b.Type == "epic":
		return errors.New("an epic is planned through its beads")
	case b.Status == beadtype.StatusClosed:
		return errors.New("it is closed")
	case b.Stage() != "":
		return errors.New("you selected it; only dropping it is left")
	case b.Assignee != "":
		return fmt.Errorf("%s holds it", b.Assignee)
	case b.Has(beadtype.Replan):
		return errors.New("the planner is replanning it already")
	}
	return nil
}

// LeadAnswer is the lead's answer to one of the planner's questions: "ok"
// for the recommendation, an option's letter, or their own words.
type LeadAnswer struct {
	Choice string `json:"choice"`
	Text   string `json:"text"`
}

// ReplanAnswer renders the lead's answers to the planner's questions qs,
// in order, and their note, as the planner reads them. An answer may be
// left out (no choice, no words), but not all of them with no note, unless
// the planner asked nothing: then it is "", and the lead only sends the
// bead to the planner.
func ReplanAnswer(qs []contract.Question, as []LeadAnswer, note string) (string, error) {
	if len(as) > len(qs) {
		return "", fmt.Errorf("%d answers to %d questions; look again", len(as), len(qs))
	}
	var b strings.Builder
	for i, a := range as {
		q := qs[i]
		var ans string
		switch t := strings.TrimSpace(a.Text); {
		case a.Choice == "ok":
			o, _ := q.Choice(q.Pick)
			ans = "OK, as you recommend: " + o.Choice
		case a.Choice != "":
			o, ok := q.Choice(a.Choice)
			if !ok {
				return "", fmt.Errorf("question %d has no option %s", i+1, a.Choice)
			}
			ans = a.Choice + ") " + o.Choice
		case t != "":
			ans = t
		default:
			continue
		}
		fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, strings.Join(strings.Fields(q.Ask), " "), ans)
	}
	if n := strings.TrimSpace(note); n != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(n + "\n")
	}
	switch {
	case b.Len() == 0 && len(qs) == 0:
		return "", nil
	case b.Len() == 0:
		return "", errors.New("answer a question or say what to change")
	}
	return "The lead's answers for the planner:\n\n" + b.String(), nil
}

// Send is what the lead's send on a Backlog bead does.
type Send struct {
	// Then is "" to send the bead to the planner, with Answer (which may be
	// "": plan it with nothing new), or contract.ThenPark or ThenClose, done
	// at once, with no planner round.
	Then   string
	Answer string
	// Why is the option that parks or closes it, in the lead's words.
	Why string
}

// PlanSend decides what the lead's answers as to the planner's questions qs
// and their note do, after rounds sends with answers. An option that closes
// the bead wins over one that parks it, and either over the rest; the
// planner asks at most contract.MaxPlanRounds times.
func PlanSend(qs []contract.Question, as []LeadAnswer, note string, rounds int) (Send, error) {
	var send Send
	for i, a := range as {
		if i >= len(qs) {
			break
		}
		letter := a.Choice
		if letter == "ok" {
			letter = qs[i].Pick
		}
		o, ok := qs[i].Choice(letter)
		if !ok || o.Then == "" || send.Then == contract.ThenClose {
			continue
		}
		send.Then, send.Why = o.Then, o.Choice
	}
	if send.Then != "" {
		return send, nil
	}
	text, err := ReplanAnswer(qs, as, note)
	if err != nil {
		return Send{}, err
	}
	if text != "" && rounds >= contract.MaxPlanRounds {
		return Send{}, fmt.Errorf("the planner has asked %d times already; park it, drop it, or plan it with the planner in your terminal", rounds)
	}
	return Send{Answer: text}, nil
}

// PlannerSince is when the planner started on the lead's latest answers,
// from a bead's events oldest first; zero when it has not started, or has
// ended.
func PlannerSince(evs []Entry) time.Time {
	var since time.Time
	for _, e := range evs {
		switch e.What {
		case events.ReplanStarted:
			since = e.Time
		case events.ReplanAsked, events.ReplanEnded:
			since = time.Time{}
		}
	}
	return since
}

// said is an event in the lead's words.
var said = map[string]string{
	events.BeadFiled: "Filed", events.BeadSelected: "You selected it", events.BeadQueued: "Joined the queue", events.BeadApproved: "You approved its risks", events.BeadLeveled: "Priority computed", events.RunStarted: "A run started",
	events.RunEnded: "The run ended", events.BranchPushed: "Pushed its branch", events.PROpened: "Opened a PR",
	events.CIPassed: "CI passed", events.CIFailed: "CI failed", events.CIPending: "CI running", events.CIRerun: "CI ran again",
	events.CIRestart: "CI restarted", events.CINone: "No CI checks", events.CIWaiting: "CI waits for your approval", events.ReviewVerdict: "Reviewed",
	events.ReviewStale: "The review is out of date", events.PRConflict: "The PR conflicts", events.PRUpdated: "Updated the PR",
	events.PRMissing: "The PR is missing", events.PRMerged: "Merged", events.BeadClosed: "Closed", events.Escalated: "Asked you",
	events.Answered: "You answered", events.HandedUp: "Handed up to the advanced models", events.RunRetried: "Ran again",
	events.RunCrashed: "The run crashed", events.ReadyToMerge: "Ready to merge", events.MergeQueued: "Queued to merge",
	events.MergePending: "Merging", events.MergeRefused: "The merge was refused", events.MergeStuck: "The merge is stuck",
	events.MergeHeld: "Merges held", events.StateUnreadable: "Its state could not be read", events.DropRequested: "You asked to drop it",
	events.DropFailed: "Dropping failed", events.BeadUnreadied: "No longer ready", events.RefineStarted: "Refinement started",
	events.RefineMove: "Refined", events.RefineEnded: "Refinement ended", events.RefineNotes: "Refinement notes",
	events.ReplanAsked: "Sent to the planner", events.ReplanStarted: "The planner started", events.BeadParked: "Parked",
	events.ReplanEnded: "The planner ended", events.RunProblem: "The run reported a problem",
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

// riskLabels are the labels of the named risks.
func riskLabels(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = beadtype.RiskLabel(n)
	}
	return out
}
