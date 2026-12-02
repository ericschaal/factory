// Package runrec reads and writes run records, the bead comments that carry
// every run's outcome (docs/dispatcher.md, "Beads, stages and records").
//
// The dispatcher writes every record as `factory-run v2`: the header line,
// then one JSON document (Doc). Records written by agents before the
// dispatcher took that over are `factory-run v1` key: value text; they are
// still read, so beads already in flight keep their history, and never
// written.
package runrec

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/contract"
)

// Header is the first line of a v1 record; HeaderV2 of a v2 record.
const (
	Header   = "factory-run v1"
	HeaderV2 = "factory-run v2"
)

// Skill values. Dispatcher is the dispatcher's own record (crash, timeout,
// interruption, CI result, merge-gate result).
const (
	SkillImplement = "implement-bead"
	SkillReview    = "review-pr"
	SkillPlan      = "plan-beads"
	SkillDispatch  = "dispatcher"
)

// Dispatcher record modes.
const (
	ModeCrash       = "crash"       // a run ended without the outcome contract
	ModeTimeout     = "timeout"     // a run was killed at the timeout
	ModeInterrupted = "interrupted" // usage limit or dispatcher shutdown; not a failure
	ModeCI          = "ci"          // CI result moved the bead
	ModeMerge       = "merge"       // merge gate sent the bead back, or escalated
	ModeRerun       = "rerun"       // failed CI jobs were rerun at a head
	ModeUpdate      = "update"      // the PR conflicts with the base branch: the author merges it in
	ModeNoPR        = "no-pr"       // a bead past implement had no PR: sent back to implement
)

// Record is one parsed run record.
type Record struct {
	Fields    map[string]string
	Followups []Followup // v1 only; a v2 review keeps them in Review
	Question  string     // the question block as text, if any
	Review    *contract.ReviewRecord
	Implement *contract.Implement // a v2 implement record's result
	Rerun     *Rerun              // a v2 rerun record's facts
	Author    string              // bd comment author
	Created   time.Time
}

// Doc is a v2 record.
type Doc struct {
	Run       string                 `json:"run"`
	Skill     string                 `json:"skill"`
	Mode      string                 `json:"mode"`
	Model     string                 `json:"model"`
	Session   string                 `json:"session"`
	Started   time.Time              `json:"started"`
	Ended     time.Time              `json:"ended"`
	Outcome   string                 `json:"outcome"`
	PR        string                 `json:"pr"`
	Head      string                 `json:"head"`
	Handoff   string                 `json:"handoff"`
	Question  *contract.Question     `json:"question,omitempty"`
	Review    *contract.ReviewRecord `json:"review,omitempty"`
	Implement *contract.Implement    `json:"implement,omitempty"`
	Rerun     *Rerun                 `json:"rerun,omitempty"`
}

// Rerun is what a rerun record keeps: why, and which checks.
type Rerun struct {
	Kind   string   `json:"kind"` // infra or flaky
	Checks []string `json:"checks"`
	Links  []string `json:"links,omitempty"` // each check's failed job, in the same order
}

// V2 reports whether the dispatcher wrote the record in the typed format.
func (r *Record) V2() bool { return r.Fields["version"] == "2" }

// Followup is one `- title | type | priority | why` line under a v1
// record's followups:.
type Followup struct {
	Title, Type, Priority, Why string
}

// Get returns a field, "" if absent.
func (r *Record) Get(k string) string { return r.Fields[k] }

// Skill, Mode, Outcome, Model, Session, PR, Head, Verdict are shorthands.
func (r *Record) Skill() string   { return r.Fields["skill"] }
func (r *Record) Mode() string    { return r.Fields["mode"] }
func (r *Record) Outcome() string { return r.Fields["outcome"] }
func (r *Record) Model() string   { return r.Fields["model"] }
func (r *Record) Session() string { return r.Fields["session"] }
func (r *Record) Run() string     { return r.Fields["run"] }
func (r *Record) Verdict() string { return r.Fields["verdict"] }
func (r *Record) Handoff() string { return r.Fields["handoff"] }

// PR returns the pr: field, "" for none.
func (r *Record) PR() string {
	if p := r.Fields["pr"]; p != "none" {
		return p
	}
	return ""
}

// Head returns the head: field, "" for none.
func (r *Record) Head() string {
	if h := r.Fields["head"]; h != "none" {
		return h
	}
	return ""
}

// Failure reports whether this is a dispatcher record of a failed run.
func (r *Record) Failure() bool {
	return r.Skill() == SkillDispatch && (r.Mode() == ModeCrash || r.Mode() == ModeTimeout)
}

// Parse parses one comment. ok is false when it is not a run record.
func Parse(text string) (*Record, bool) {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "```"))
	if body, ok := strings.CutPrefix(text, HeaderV2+"\n"); ok {
		return parseV2(body)
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != Header {
		return nil, false
	}
	r := &Record{Fields: map[string]string{}}
	var block string // "followups", "question" or "" for plain keys
	var lastKey string
	var question []string
	for _, ln := range lines[1:] {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "```" {
			continue
		}
		indented := ln != strings.TrimLeft(ln, " \t")
		if block == "followups" && strings.HasPrefix(trimmed, "- ") {
			if f, ok := parseFollowup(strings.TrimPrefix(trimmed, "- ")); ok {
				r.Followups = append(r.Followups, f)
			}
			continue
		}
		if block == "question" && (indented || strings.HasPrefix(trimmed, "options:") || strings.HasPrefix(trimmed, "pick:")) {
			question = append(question, ln)
			if k, v, ok := strings.Cut(trimmed, ":"); ok && !indented {
				r.Fields[k] = strings.TrimSpace(v)
			}
			continue
		}
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok || indented || strings.Contains(k, " ") {
			// Continuation of a multi-line value such as handoff.
			if lastKey != "" && trimmed != "" {
				r.Fields[lastKey] += "\n" + trimmed
			}
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		block = ""
		switch k {
		case "followups":
			block = "followups"
			lastKey = ""
			continue
		case "question":
			block = "question"
			question = append(question, ln)
		}
		r.Fields[k] = v
		lastKey = k
	}
	r.Question = strings.TrimSpace(strings.Join(question, "\n"))
	return r, true
}

func parseFollowup(s string) (Followup, bool) {
	p := strings.Split(s, "|")
	if len(p) < 3 {
		return Followup{}, false
	}
	f := Followup{Title: strings.TrimSpace(p[0]), Type: strings.TrimSpace(p[1]), Priority: strings.TrimSpace(p[2])}
	if len(p) > 3 {
		f.Why = strings.TrimSpace(strings.Join(p[3:], "|"))
	}
	return f, f.Title != ""
}

// Comment is a bead comment as bd returns it.
type Comment struct {
	Author  string    `json:"author"`
	Text    string    `json:"text"`
	Created time.Time `json:"created_at"`
}

// History is a bead's comments, oldest first, with the records parsed.
type History struct {
	Comments []Comment
	Records  []*Record // in the same order; nil for a plain comment
}

// NewHistory parses every comment.
func NewHistory(cs []Comment) *History {
	h := &History{Comments: cs, Records: make([]*Record, len(cs))}
	for i, c := range cs {
		if r, ok := Parse(c.Text); ok {
			r.Author, r.Created = c.Author, c.Created
			h.Records[i] = r
		}
	}
	return h
}

// Latest returns the newest record that matches, or nil.
func (h *History) Latest(match func(*Record) bool) *Record {
	for i := len(h.Records) - 1; i >= 0; i-- {
		if r := h.Records[i]; r != nil && (match == nil || match(r)) {
			return r
		}
	}
	return nil
}

// PR is the pr: of the latest record that has one.
func (h *History) PR() string {
	if r := h.Latest(func(r *Record) bool { return r.PR() != "" }); r != nil {
		return r.PR()
	}
	return ""
}

// Author is the latest implement-bead record: its model and session.
func (h *History) Author() *Record {
	return h.Latest(func(r *Record) bool { return r.Skill() == SkillImplement })
}

// FactoryAuthor prefixes the bd actor of every factory run and of the
// dispatcher itself.
const FactoryAuthor = "factory-"

// fromLead reports whether comment i is the lead's: a plain comment (not a
// run record) by someone other than a factory run. A factory run's comment
// that is not a valid record (a garbled record) is not the lead's.
func (h *History) fromLead(i int) bool {
	return h.Records[i] == nil && !strings.HasPrefix(h.Comments[i].Author, FactoryAuthor)
}

// SinceLead is the history after the lead's latest comment, or all of it
// when the lead has not commented. Counts the dispatcher keeps for its own
// escalations read it, so the lead's answer starts them afresh.
func (h *History) SinceLead() *History {
	if h == nil {
		return nil
	}
	for i := len(h.Records) - 1; i >= 0; i-- {
		if h.fromLead(i) {
			return &History{Comments: h.Comments[i+1:], Records: h.Records[i+1:]}
		}
	}
	return h
}

// RecentFailures counts failed runs since the last real progress: newest
// first, it counts dispatcher crash and timeout records, skips interruptions
// (a usage limit is not a failure) and stops at anything else, including a
// comment from the lead, so an answered escalation starts a fresh count.
// A comment from a factory run that is not a valid record (a garbled record)
// is skipped: it is not progress, and must not reset the count.
func (h *History) RecentFailures() int {
	n := 0
	for i := len(h.Records) - 1; i >= 0; i-- {
		r := h.Records[i]
		switch {
		case h.fromLead(i):
			return n
		case r == nil:
			continue
		case r.Failure():
			n++
		case r.Skill() == SkillDispatch && r.Mode() == ModeInterrupted:
			continue
		default:
			return n
		}
	}
	return n
}

// Attempts counts failed runs in the bead's whole history (for the event log).
func (h *History) Attempts() int {
	n := 0
	for _, r := range h.Records {
		if r != nil && (r.Skill() == SkillImplement || r.Failure()) {
			n++
		}
	}
	return n
}

func parseV2(body string) (*Record, bool) {
	var d Doc
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &d); err != nil {
		return nil, false
	}
	none := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	r := &Record{Review: d.Review, Implement: d.Implement, Rerun: d.Rerun, Fields: map[string]string{
		"version": "2",
		"run":     d.Run, "skill": d.Skill, "mode": d.Mode, "model": none(d.Model), "session": none(d.Session),
		"started": d.Started.UTC().Format(time.RFC3339), "ended": d.Ended.UTC().Format(time.RFC3339),
		"outcome": d.Outcome, "pr": none(d.PR), "head": none(d.Head), "handoff": d.Handoff,
	}}
	if d.Review != nil {
		r.Fields["verdict"] = d.Review.Verdict
		r.Fields["round"] = strconv.Itoa(d.Review.Round)
	}
	if d.Question != nil {
		r.Question = d.Question.Text()
		r.Fields["question"] = d.Question.Ask
	}
	return r, true
}

// Write builds a v2 record. Skill defaults to the dispatcher's own.
type Write struct {
	Run, Skill, Mode, Model, Session, Outcome, PR, Head, Handoff string
	Started, Ended                                               time.Time
	Question                                                     *contract.Question
	Review                                                       *contract.ReviewRecord
	Implement                                                    *contract.Implement
	Rerun                                                        *Rerun
}

// String renders the record.
func (w Write) String() string {
	d := Doc{Run: w.Run, Skill: w.Skill, Mode: w.Mode, Model: w.Model, Session: w.Session,
		Started: w.Started.UTC().Truncate(time.Second), Ended: w.Ended.UTC().Truncate(time.Second),
		Outcome: w.Outcome, PR: w.PR, Head: w.Head, Handoff: strings.TrimSpace(w.Handoff),
		Question: w.Question, Review: w.Review, Implement: w.Implement, Rerun: w.Rerun}
	if d.Skill == "" {
		d.Skill = SkillDispatch
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		panic(err) // plain data; cannot fail
	}
	return HeaderV2 + "\n" + string(b) + "\n"
}

// GetOr returns a field, or def when the record is nil or lacks it.
func (r *Record) GetOr(k, def string) string {
	if r == nil || r.Fields[k] == "" {
		return def
	}
	return r.Fields[k]
}
