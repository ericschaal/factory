package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

// State is everything the pipeline remembers about one bead between ticks:
// the facts its decisions read. Step computes it one event at a time, and
// the dispatcher stores it on the bead with each move. It keeps facts, never conclusions:
// whether an approval still holds, whether the PR is behind and how CI stands
// are derived each tick from GitHub and git.
//
// Groups that belong to one PR or one head carry that key. A reader passes
// the PR or head it is looking at, and a group kept for another one reads as
// empty, so a new PR or a new push needs no reset.
type State struct {
	// V is the version of this layout, StateVersion.
	V int `json:"v"`
	// PR is the bead's PR, from the latest record that names one.
	PR            string   `json:"pr,omitempty"`
	ObservedPaths []string `json:"observed_paths,omitempty"`
	// Author is the latest implement run.
	Author *Author `json:"author,omitempty"`
	// Authors are the models of the bead's implement runs, first run first.
	Authors []string `json:"authors,omitempty"`
	// Stopped is the implement run a restart or a usage limit stopped, for
	// the next implement run to resume. Any later record clears it, a crash
	// or timeout included: that run starts fresh.
	Stopped *Stopped `json:"stopped,omitempty"`
	// Failures counts failed runs (crash, timeout) since the last progress.
	// An interruption leaves it as it is; anything else, the lead's answer
	// included, starts it over.
	Failures    int    `json:"failures,omitempty"`
	FailedModel string `json:"failed_model,omitempty"`
	// Infra counts the runs in a row the container runtime failed
	// (InfraQuestion); any other record or an answer starts it over.
	Infra int `json:"infra,omitempty"`
	// Changes is why the bead is at stage:changes: ChangesReview, ChangesCI,
	// ChangesUpdate or "".
	Changes string `json:"changes,omitempty"`
	// Review is the review history of one PR.
	Review Review `json:"review"`
	// Reruns are the CI reruns at one head.
	Reruns Reruns `json:"reruns"`
	// Merges are the merges asked at one head that left the PR open, and
	// the CI restarts there.
	Merges Merges `json:"merges"`
	// Discovered maps each title an implement run reported a discovered bead
	// under, lowercased, to the bead filed for it: a later round reporting
	// it again is not filed twice, whatever the bead is called now.
	Discovered map[string]string `json:"discovered,omitempty"`
	// Found are the beads the dispatcher found to file and has not filed
	// yet, whatever the bead did since.
	Found []runrec.Bead `json:"found,omitempty"`
	// NoPR: the dispatcher sent the bead back to implement for a missing PR
	// since the lead's latest answer.
	NoPR bool `json:"no_pr,omitempty"`
	// HandedUp is why the latest implement run handed the bead up to the
	// advanced models, for the next run's brief; "" when it did not.
	HandedUp string `json:"handed_up,omitempty"`
	// Reshaped is the reason an implement run sent the bead back to
	// refinement, so a second reshape asks the lead naming both reasons
	// instead of looping. The lead's answer starts it over.
	Reshaped string `json:"reshaped,omitempty"`
	// Answer is what the lead wrote since the last skill run, for its brief.
	Answer string `json:"answer,omitempty"`
	// LeadAnswers holds committed answers since queueing. Nil means the
	// bead still reads its legacy answer history from the event log.
	LeadAnswers []contract.LeadAnswer `json:"lead_answers,omitzero"`
	// Question is the latest question asked of the lead.
	Question *contract.Question `json:"question,omitempty"`
	// Planning are the questions the planner asks the lead before the bead
	// can be ready, from its latest plan record.
	Planning   []contract.Question `json:"planning,omitempty"`
	WritePaths []string            `json:"write_paths,omitempty"`
	// Covered are the risks the bead's latest spec has as covered by its
	// goal, with the goal's words quoted; the bead's labels say which still
	// hold (CoveredRisks).
	Covered []contract.Covered `json:"covered,omitempty"`
	// PlanRounds counts the times the lead sent the planner answers, and
	// ReplanFailed is why the latest replan failed, "" when it did not.
	PlanRounds   int    `json:"plan_rounds,omitempty"`
	ReplanFailed string `json:"replan_failed,omitempty"`

	PlanEdit *PlanEdit `json:"plan_edit,omitempty"`
	// Updated is the time of the latest record.
	Updated time.Time `json:"updated"`
}

// lastPlanRound reports whether the planner has exhausted its rounds with the lead.
func (s State) lastPlanRound() bool {
	return s.PlanRounds >= contract.MaxPlanRounds
}

// Stopped is a stopped implement run's model and session.
type Stopped struct {
	Model   string `json:"model"`
	Session string `json:"session"`
}

// Author is the latest implement run: who wrote the branch, and what it said
// about the head it left.
type Author struct {
	Model   string `json:"model,omitempty"`
	Session string `json:"session,omitempty"` // "" when it cannot be resumed
	Head    string `json:"head,omitempty"`
	// Flaky is the author's claim that the failed checks at Head are flaky.
	Flaky *contract.Flaky `json:"flaky,omitempty"`
}

// Review is the review history of one PR.
type Review struct {
	PR string `json:"pr,omitempty"`
	// Changes counts changes verdicts: the round of the next review is one more.
	Changes int `json:"changes,omitempty"`
	// Verdict and Head are the latest review's.
	Verdict string `json:"verdict,omitempty"`
	Head    string `json:"head,omitempty"`
	// Items are the latest review's open items.
	Items []contract.Item `json:"items,omitempty"`
	// LastItem is the highest item number used, so numbers are never reused.
	LastItem int `json:"last_item,omitempty"`
	// Answered is Changes when the lead last answered: the round budget
	// starts over there, so open items reach the lead once a budget.
	Answered int `json:"answered,omitempty"`
	// Since is the time of the first merge verdict: the PR's place in the
	// merge line, kept when it goes back for changes and is approved again.
	Since time.Time `json:"since"`
}

// Reruns are the CI reruns at one head.
type Reruns struct {
	Head string `json:"head,omitempty"`
	// GitHub can still show the old jobs just after a rerun request.
	Requested time.Time `json:"requested,omitzero"`
	Links     []string  `json:"links,omitempty"`
	// Infra counts infra reruns since the lead's latest answer: the answer
	// reruns the jobs instead of asking again.
	Infra int `json:"infra,omitempty"`
	// Flaky is the latest flaky rerun, nil before one.
	Flaky *runrec.Rerun `json:"flaky,omitempty"`
	// Flakies counts flaky reruns since the lead's latest answer: more than
	// one means GitHub refused the ones before (see TriageCI).
	Flakies int `json:"flakies,omitempty"`
	// Confirmed: CI passed at Head after the flaky rerun, and the beads for
	// its flaky checks were found (State.Found).
	Confirmed bool `json:"confirmed,omitempty"`
}

// Merges are the merges asked at one head that left the PR open (GitHub
// refused them, or accepted them and had not merged the PR), and the CI
// restarts asked there when its checks stopped reporting (Stalled).
type Merges struct {
	Head string `json:"head,omitempty"`
	// Count counts them since the lead's latest answer.
	Count int `json:"count,omitempty"`
	// First and Last are when the first and the latest of them were asked.
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	// Refused is GitHub's refusal of the latest, "" when GitHub accepted it.
	Refused string `json:"refused,omitempty"`
	// Restarts counts the CI restarts since the lead's latest answer.
	Restarts int `json:"restarts,omitempty"`
	// Since is when the latest CI restart or the lead's latest answer
	// started the wait for checks over; zero before either.
	Since time.Time `json:"since"`
}

// Event is one thing that happened to a bead: a record that a run or the
// dispatcher wrote, or the lead's answer.
type Event struct {
	At     time.Time
	Record *runrec.Doc // nil for an answer
	Answer string
	// Replan: the answer is for the planner, to replan the bead with.
	Replan bool
}

// StateVersion is the layout of State that this dispatcher reads and writes.
// A change that an older dispatcher would misread bumps it.
const StateVersion = 1

// ErrStateUnreadable: the state stored on a bead does not decode, or is
// another version.
var ErrStateUnreadable = errors.New("unreadable state")

// LoadState reads the state stored on a bead. ok is false when the bead has
// none. A state this dispatcher cannot read is an error, never a guess.
func LoadState(b *beadtype.Bead) (s State, ok bool, err error) {
	raw, ok := b.Metadata[beadtype.MetaKey]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return State{}, false, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return State{}, true, fmt.Errorf("%s: metadata %s: %w: %w", b.ID, beadtype.MetaKey, ErrStateUnreadable, err)
	}
	if s.V != StateVersion {
		return State{}, true, fmt.Errorf("%s: metadata %s: %w: version %d, this dispatcher reads %d", b.ID, beadtype.MetaKey, ErrStateUnreadable, s.V, StateVersion)
	}
	return s, true, nil
}

// Step is the state after e. It is pure: the time comes from the event.
func Step(s State, e Event) State {
	s.V = StateVersion
	d := e.Record
	if d == nil {
		return stepAnswer(s, e)
	}
	dispatcher := d.Skill == runrec.SkillDispatch
	if dispatcher && d.Mode == runrec.ModeQueued {
		return s // bookkeeping an earlier queue wrote, not activity
	}
	s = stepRecord(s, d, e.At)
	if dispatcher && (d.Mode == runrec.ModeFound || d.Mode == runrec.ModeFiled) {
		// Bookkeeping on what to file: nothing happened to the bead itself.
		return stepFound(s, d)
	}
	s = stepAttempt(s, d)
	switch d.Skill {
	case runrec.SkillImplement:
		return stepImplement(s, d)
	case runrec.SkillReview:
		s.Changes = ChangesReview
		s.Review = stepReview(s.Review, d, e.At)
	case runrec.SkillDispatch:
		return stepDispatch(s, d)
	}
	return s
}

// stepAnswer takes the lead's answer: it joins the answers the next run
// owes, and what was counted towards asking the lead starts over.
func stepAnswer(s State, e Event) State {
	if a := strings.TrimSpace(e.Answer); a != "" {
		s.Answer = joinAnswer(s.Answer, a)
	}
	if e.Replan {
		if strings.TrimSpace(e.Answer) != "" {
			s.PlanRounds++
		}
		s.ReplanFailed = ""
	}
	s.Failures, s.FailedModel = 0, ""
	s.Reruns.Requested, s.Reruns.Links = time.Time{}, nil
	s.NoPR, s.Reshaped, s.Reruns.Infra, s.Reruns.Flakies, s.Infra = false, "", 0, 0, 0
	s.Review.Answered = s.Review.Changes
	s.Merges = Merges{Head: s.Merges.Head, Since: e.At}
	return s
}

// stepRecord keeps what any record may carry, whoever wrote it.
func stepRecord(s State, d *runrec.Doc, at time.Time) State {
	s.Updated = at
	if d.PR != "" && d.PR != s.PR {
		s.PR, s.ObservedPaths = d.PR, nil
	}
	if d.Question != nil {
		s.Question = d.Question
	}
	if d.Skill == runrec.SkillPlan {
		s.Planning, s.ReplanFailed = d.Planning, ""
	}
	if d.WritesSpec() {
		s.Covered = d.Covered
	}
	if len(d.Discovered) > 0 {
		m := maps.Clone(s.Discovered)
		if m == nil {
			m = map[string]string{}
		}
		for _, f := range d.Discovered {
			m[strings.ToLower(f.Title)] = f.ID
		}
		s.Discovered = m
	}
	if d.Skill == runrec.SkillDispatch && d.Mode == runrec.ModeReplan {
		s.ReplanFailed = d.Handoff
	}
	return s
}

// stepAttempt counts how the run the record is about ended: the failures
// and infra interruptions in a row, the session an interruption left to
// resume, and whether the lead's answer was handed on.
func stepAttempt(s State, d *runrec.Doc) State {
	dispatcher := d.Skill == runrec.SkillDispatch
	interrupted := dispatcher && d.Mode == runrec.ModeInterrupted
	infra := s.Infra
	s.Infra = 0
	if interrupted && d.Infra {
		s.Infra = infra + 1
	}
	s.Stopped = nil
	if interrupted && d.Session != "" && d.Model != "" {
		s.Stopped = &Stopped{Model: d.Model, Session: d.Session}
	}
	switch {
	case dispatcher && (d.Mode == runrec.ModeCrash || d.Mode == runrec.ModeTimeout):
		s.Failures++
		s.FailedModel = d.Model
	case interrupted:
	default:
		s.Failures, s.FailedModel = 0, ""
	}
	// A hand-up hands nothing on either: the next run still owes the
	// lead's answer.
	if !dispatcher && !handedUp(d) {
		s.Answer = ""
	}
	return s
}

// handedUp reports whether the record is an implement run's hand-up.
func handedUp(d *runrec.Doc) bool {
	return d.Implement != nil && d.Implement.Outcome.Kind == contract.OutcomeAdvanced
}

func stepImplement(s State, d *runrec.Doc) State {
	up := handedUp(d)
	// An escalation or a hand-up hands nothing on: the next run still
	// owes the review items, CI failures or update.
	if d.Outcome != beadtype.NeedsHuman && !up {
		s.Changes = ""
	}
	s.HandedUp = ""
	if up {
		s.HandedUp = d.Implement.Outcome.Advanced
	}
	if d.Implement != nil && d.Implement.Outcome.Kind == contract.OutcomeReshape && d.Outcome != beadtype.NeedsHuman {
		s.Reshaped = strings.TrimSpace(d.Implement.Outcome.Reshape)
	}
	a := &Author{Model: d.Model, Head: d.Head}
	if d.Implement != nil {
		if d.Outcome == beadtype.StageCI && d.Implement.Outcome.Kind == contract.OutcomeDone {
			s.ObservedPaths = d.ObservedPaths
		}
		a.Flaky = d.Implement.Outcome.Flaky
		if d.Session != "none" {
			a.Session = d.Session
		}
	}
	s.Author = a
	if d.Model != "" && d.Model != "none" && !slices.Contains(s.Authors, d.Model) {
		s.Authors = append(s.Authors, d.Model)
	}
	return s
}

func stepDispatch(s State, d *runrec.Doc) State {
	switch d.Mode {
	case runrec.ModeCrash, runrec.ModeTimeout, runrec.ModeInterrupted:
	case runrec.ModeModel:
		// Asked before any run: the run after the answer still owes them.
	case runrec.ModeRerun:
		s.Reruns = stepRerun(s.Reruns, d)
	case runrec.ModeMergeTry:
		s.Merges = stepMerge(s.Merges, d)
	case runrec.ModeStalled:
		s.Merges = stepStalled(s.Merges, d)
	case runrec.ModeCI:
		s.Changes = ChangesCI
	case runrec.ModeUpdate:
		s.Changes = ChangesUpdate
	default:
		s.Changes = ""
	}
	if d.Mode == runrec.ModeNoPR && d.Outcome == beadtype.StageImplement {
		s.NoPR = true
		s.ObservedPaths = nil
	}
	return s
}

func stepReview(r Review, d *runrec.Doc, at time.Time) Review {
	if d.PR == "" || d.Review == nil || !d.Review.Reviewed() {
		return r
	}
	if r.PR != d.PR {
		r = Review{PR: d.PR}
	}
	rr := d.Review
	r.Verdict, r.Head, r.Items = rr.Verdict, d.Head, rr.Items
	switch rr.Verdict {
	case contract.VerdictChanges:
		r.Changes++
	case contract.VerdictMerge:
		if r.Since.IsZero() {
			r.Since = at
		}
	}
	for _, it := range rr.Items {
		r.LastItem = max(r.LastItem, it.N)
	}
	return r
}

func stepRerun(r Reruns, d *runrec.Doc) Reruns {
	if d.Rerun == nil || d.Head == "" {
		return r
	}
	if r.Head != d.Head {
		r = Reruns{Head: d.Head}
	}
	r.Requested, r.Links = d.Ended, d.Rerun.Links
	switch d.Rerun.Kind {
	case RerunInfra:
		r.Infra++
	case RerunFlaky:
		r.Flaky = d.Rerun
		r.Flakies++
	}
	return r
}

func stepMerge(m Merges, d *runrec.Doc) Merges {
	if d.MergeTry == nil || d.Head == "" {
		return m
	}
	if m.Head != d.Head {
		m = Merges{Head: d.Head}
	}
	m.Count++
	if m.First.IsZero() {
		m.First = d.Ended
	}
	m.Last, m.Refused = d.Ended, d.MergeTry.Refused
	return m
}

// stepStalled counts a CI restart, at the head it left; the question to the
// lead only keys the group to its head, for the answer to start over.
func stepStalled(m Merges, d *runrec.Doc) Merges {
	if d.Head == "" {
		return m
	}
	if m.Head != d.Head {
		m = Merges{Head: d.Head}
	}
	if d.Outcome != beadtype.NeedsHuman {
		m.Restarts++
		m.Since = d.Ended
	}
	return m
}

// stepFound adds the beads found (once per title) and marks the flaky rerun
// at the record's head confirmed, or takes out the beads filed.
func stepFound(s State, d *runrec.Doc) State {
	has := func(bs []runrec.Bead, title string) bool {
		return slices.ContainsFunc(bs, func(b runrec.Bead) bool { return b.Title == title })
	}
	if d.Mode == runrec.ModeFiled {
		s.Found = slices.DeleteFunc(slices.Clone(s.Found), func(b runrec.Bead) bool { return has(d.Found, b.Title) })
		return s
	}
	if d.Head != "" && s.Reruns.Head == d.Head {
		s.Reruns.Confirmed = true
	}
	for _, b := range d.Found {
		if !has(s.Found, b.Title) {
			s.Found = append(s.Found, b)
		}
	}
	return s
}

func joinAnswer(have, add string) string {
	if have == "" {
		return add
	}
	return have + "\n\n" + add
}

// AuthorModels are the models that wrote implement runs on the bead. A
// state stored before Authors was kept names only the latest author.
func (s State) AuthorModels() []string {
	out := slices.Clone(s.Authors)
	if s.Author != nil && s.Author.Model != "" && s.Author.Model != "none" && !slices.Contains(out, s.Author.Model) {
		out = append(out, s.Author.Model)
	}
	return out
}

// QuestionID is the id of the bead's latest question; "" when it has none.
func (s State) QuestionID() string {
	if s.Question == nil {
		return ""
	}
	return s.Question.ID
}

// NextQuestionID is the id of the next question asked on the bead: its
// questions are numbered 1, 2, … from the latest one, which a question
// stored before ids were kept counts as 0.
func (s State) NextQuestionID() string {
	n, _ := strconv.Atoi(s.QuestionID())
	return strconv.Itoa(n + 1)
}

// ReviewOf is the review history of prURL; empty for another PR.
func (s State) ReviewOf(prURL string) Review {
	if prURL == "" || s.Review.PR != prURL {
		return Review{PR: prURL}
	}
	return s.Review
}

// RerunsAt are the reruns at head; none for another head.
func (s State) RerunsAt(head string) Reruns {
	if head == "" || s.Reruns.Head != head {
		return Reruns{Head: head}
	}
	return s.Reruns
}

// MergesAt are the merges asked at head that left the PR open; none for
// another head.
func (s State) MergesAt(head string) Merges {
	if head == "" || s.Merges.Head != head {
		return Merges{Head: head}
	}
	return s.Merges
}

// FlakyAt is the author's flaky claim about head, nil if it made none there:
// a claim is about one head, and a new push needs a new one.
func (s State) FlakyAt(head string) *contract.Flaky {
	if s.Author == nil || head == "" || s.Author.Head != head {
		return nil
	}
	return s.Author.Flaky
}
