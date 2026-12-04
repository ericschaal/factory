package pipeline

import (
	"errors"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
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
		Ready: b.Has(beadtype.Ready)}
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
