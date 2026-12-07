package pipeline

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// The board's columns, in order: a bead waits in the Backlog until the lead
// selects it, then the factory carries it to Done.
const (
	ColBacklog      = "backlog"
	ColSelected     = "selected"
	ColImplementing = "implementing"
	ColCI           = "ci"
	ColReview       = "review"
	ColMerge        = "merge"
	ColDone         = "done"
)

// Columns are the board's columns in order.
var Columns = []string{ColBacklog, ColSelected, ColImplementing, ColCI, ColReview, ColMerge, ColDone}

// DoneFor is how long a closed bead stays in Done.
const DoneFor = 7 * 24 * time.Hour

// Column is the board column bead b shows in, "" for none: epics are only
// names on their beads, and a bead closed longer than DoneFor has left the
// board. A selected bead nobody has taken yet waits in Selected; one a run
// holds, or one sent back for changes, is Implementing.
func Column(b *beadtype.Bead, now time.Time) string {
	switch {
	case b.Type == "epic":
		return ""
	case b.Status == "closed":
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
		return ColImplementing
	case beadtype.StageChanges:
		return ColImplementing
	case beadtype.StageCI:
		return ColCI
	case beadtype.StageReview:
		return ColReview
	case beadtype.StageMerge:
		return ColMerge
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
	Risks    []string `json:"risks,omitempty"`    // the lead's words for the risks it names
	Waiting  bool     `json:"waiting,omitempty"`  // it waits for the lead's answer
	Dropping bool     `json:"dropping,omitempty"` // the lead asked to drop it
	Holder   string   `json:"holder,omitempty"`   // the run or person holding it
	Ready    bool     `json:"ready,omitempty"`    // the planner judged it ready
	Parent   string   `json:"parent,omitempty"`   // its epic
	Epic     string   `json:"epic,omitempty"`     // its epic's title
	// Updated is when it last changed, to show the latest Done first.
	Updated time.Time `json:"updated"`
	// Selectable: the lead may select it now. Seen is its content as the
	// board showed it; a select with another Seen is refused. NotWhy says
	// why a ready bead cannot be selected.
	Selectable bool   `json:"selectable,omitempty"`
	Seen       string `json:"seen,omitempty"`
	NotWhy     string `json:"notWhy,omitempty"`
}

// Board is b as the board shows it in column col. b must be the bead as
// bd show returns it when it is ready, so that Selectable checks the whole
// bar and Seen is the hash Select compares.
func Board(b *beadtype.Bead, col string) BoardBead {
	v := BoardBead{ID: b.ID, Title: b.Title, Type: b.Type, Priority: b.Priority, Column: col, Risks: beadtype.RiskWords(b.Labels),
		Waiting: b.Has(beadtype.NeedsHuman), Dropping: b.Has(beadtype.DropRequested), Holder: b.Assignee,
		Ready: b.Has(beadtype.Ready), Parent: b.Parent, Updated: b.UpdatedAt}
	for _, l := range b.Labels {
		if size, ok := strings.CutPrefix(l, "size:"); ok {
			v.Size = size
		}
	}
	if col == ColBacklog && v.Ready {
		if _, err := Selectable(b); err != nil {
			v.NotWhy = err.Error()
		} else {
			v.Selectable, v.Seen = true, Hash(b)
		}
	}
	return v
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
	Deps        []Ref          `json:"deps,omitempty"`
	Children    []Ref          `json:"children,omitempty"`
	PR          string         `json:"pr,omitempty"`
	Question    *BoardQuestion `json:"question,omitempty"`
	History     []Entry        `json:"history,omitempty"`
}

// Detail is b in full in column col, with its state s; title names the
// other beads it refers to. The question is there only while the bead waits
// for the lead, so an answer to it is never late.
func Detail(b *beadtype.Bead, col string, s State, title func(id string) string) BeadDetail {
	d := BeadDetail{BoardBead: Board(b, col), Description: b.Description, Acceptance: b.AcceptanceCriteria,
		Design: b.Design, PR: s.PR}
	if b.Parent != "" {
		d.Parent = &Ref{ID: b.Parent, Title: title(b.Parent)}
	}
	for _, dep := range b.Dependencies {
		if dep.Type == "blocks" && dep.DependsOn != b.Parent {
			d.Deps = append(d.Deps, Ref{ID: dep.DependsOn, Title: title(dep.DependsOn)})
		}
	}
	if q := s.Question; d.Waiting && q != nil && q.Proposal != "" {
		bq := &BoardQuestion{ID: s.QuestionID(), Ask: q.Ask, Proposal: q.Proposal, Why: q.Why, Pick: q.Pick}
		for i, o := range q.Options {
			bq.Options = append(bq.Options, BoardOption{Letter: string(rune('A' + i)), Choice: o.Choice,
				Consequence: o.Consequence, Waits: o.Lead == contract.LeadActs})
		}
		d.Question = bq
	}
	return d
}

// History is a bead's events and comments, newest first. An event that only
// repeats a comment written with it, as an answer's does, is left out.
func History(events, comments []Entry) []Entry {
	out := slices.Clone(comments)
	for _, e := range events {
		if !slices.ContainsFunc(comments, func(c Entry) bool {
			return e.Detail != "" && strings.HasPrefix(strings.Join(strings.Fields(c.Detail), " "), strings.TrimSuffix(e.Detail, "…")) &&
				c.Time.Sub(e.Time).Abs() < time.Minute
		}) {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b Entry) int { return b.Time.Compare(a.Time) })
	return out
}
