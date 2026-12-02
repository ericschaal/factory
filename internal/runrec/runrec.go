// Package runrec reads and writes run records, the bead comments that carry
// every run's outcome (docs/dispatcher.md, "Beads, stages and records").
//
// The dispatcher writes every record as `factory-run v2`: the header line,
// then one JSON document (Doc). The `factory-run v1` text records agents
// wrote before that are no longer read: no bead that is not closed has one.
package runrec

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/contract"
)

// HeaderV2 is the first line of a record.
const HeaderV2 = "factory-run v2"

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

// Doc is a record.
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

// Record is one parsed run record: the document, and the comment it came in.
type Record struct {
	Doc
	Author  string // bd comment author
	Created time.Time
}

// Verdict is a review record's verdict, "" for any other record.
func (r *Record) Verdict() string {
	if r.Review == nil {
		return ""
	}
	return r.Review.Verdict
}

// Ask is the record's question for the lead in one sentence, "" for none.
func (r *Record) Ask() string {
	if r == nil || r.Question == nil {
		return ""
	}
	return r.Question.Ask
}

// Failure reports whether this is a dispatcher record of a failed run.
func (r *Record) Failure() bool {
	return r.Skill == SkillDispatch && (r.Mode == ModeCrash || r.Mode == ModeTimeout)
}

// Parse parses one comment. ok is false when it is not a run record.
func Parse(text string) (*Record, bool) {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "```"))
	body, ok := strings.CutPrefix(text, HeaderV2+"\n")
	if !ok {
		return nil, false
	}
	var d Doc
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &d); err != nil {
		return nil, false
	}
	return &Record{Doc: d}, true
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

// FactoryAuthor prefixes the bd actor of every factory run and of the
// dispatcher itself.
const FactoryAuthor = "factory-"

// Write builds a record. Skill defaults to the dispatcher's own.
type Write struct {
	Run, Skill, Mode, Model, Session, Outcome, PR, Head, Handoff string
	Started, Ended                                               time.Time
	Question                                                     *contract.Question
	Review                                                       *contract.ReviewRecord
	Implement                                                    *contract.Implement
	Rerun                                                        *Rerun
}

// Doc is the record's document.
func (w Write) Doc() Doc {
	d := Doc{Run: w.Run, Skill: w.Skill, Mode: w.Mode, Model: w.Model, Session: w.Session,
		Started: w.Started.UTC().Truncate(time.Second), Ended: w.Ended.UTC().Truncate(time.Second),
		Outcome: w.Outcome, PR: w.PR, Head: w.Head, Handoff: strings.TrimSpace(w.Handoff),
		Question: w.Question, Review: w.Review, Implement: w.Implement, Rerun: w.Rerun}
	if d.Skill == "" {
		d.Skill = SkillDispatch
	}
	return d
}

// String renders the record.
func (w Write) String() string {
	b, err := json.MarshalIndent(w.Doc(), "", "  ")
	if err != nil {
		panic(err) // plain data; cannot fail
	}
	return HeaderV2 + "\n" + string(b) + "\n"
}
