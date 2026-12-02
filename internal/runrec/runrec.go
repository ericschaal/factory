// Package runrec reads and writes `factory-run v1` run records, the bead
// comments that carry every run's outcome (shared/run-contract.md).
package runrec

import (
	"fmt"
	"strings"
	"time"
)

// Header is the first line of every run record.
const Header = "factory-run v1"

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
)

// Record is one parsed run record.
type Record struct {
	Fields    map[string]string
	Followups []Followup
	Question  string // the question: block, verbatim, if any
	Author    string // bd comment author
	Created   time.Time
}

// Followup is one `- title | type | priority | why` line under followups:.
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

// Followups gathers the follow-ups of every review round, whatever its
// verdict, oldest first, one per title.
func (h *History) Followups() []Followup {
	var out []Followup
	seen := map[string]bool{}
	for _, r := range h.Records {
		if r == nil || r.Skill() != SkillReview {
			continue
		}
		for _, f := range r.Followups {
			if !seen[f.Title] {
				seen[f.Title] = true
				out = append(out, f)
			}
		}
	}
	return out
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

// RecentFailures counts failed runs since the last real progress: newest
// first, it counts dispatcher crash and timeout records, skips interruptions
// (a usage limit is not a failure) and stops at anything else, including a
// comment from the lead, so an answered escalation starts a fresh count.
func (h *History) RecentFailures() int {
	n := 0
	for i := len(h.Records) - 1; i >= 0; i-- {
		r := h.Records[i]
		switch {
		case r == nil:
			return n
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

// Write builds a dispatcher record. fields are written in the order given.
type Write struct {
	Run, Mode, Model, Session, Outcome, PR, Head, Handoff string
	Started, Ended                                        time.Time
	Question                                              string      // full question block, optional
	Extra                                                 [][2]string // more keys, written after handoff
}

// String renders the record in the contract's format.
func (w Write) String() string {
	none := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	var b strings.Builder
	fmt.Fprintln(&b, Header)
	fmt.Fprintf(&b, "run: %s\n", w.Run)
	fmt.Fprintf(&b, "skill: %s\n", SkillDispatch)
	fmt.Fprintf(&b, "mode: %s\n", w.Mode)
	fmt.Fprintf(&b, "model: %s\n", none(w.Model))
	fmt.Fprintf(&b, "session: %s\n", none(w.Session))
	fmt.Fprintf(&b, "started: %s\n", w.Started.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "ended: %s\n", w.Ended.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "outcome: %s\n", w.Outcome)
	fmt.Fprintf(&b, "pr: %s\n", none(w.PR))
	fmt.Fprintf(&b, "head: %s\n", none(w.Head))
	fmt.Fprintf(&b, "handoff: %s\n", strings.ReplaceAll(strings.TrimSpace(w.Handoff), "\n", "\n  "))
	for _, kv := range w.Extra {
		fmt.Fprintf(&b, "%s: %s\n", kv[0], kv[1])
	}
	if w.Question != "" {
		fmt.Fprintln(&b, strings.TrimSpace(w.Question))
	}
	return b.String()
}

// GetOr returns a field, or def when the record is nil or lacks it.
func (r *Record) GetOr(k, def string) string {
	if r == nil || r.Fields[k] == "" {
		return def
	}
	return r.Fields[k]
}
