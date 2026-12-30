package board

import (
	"errors"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/pipeline"
)

// Beads is one read of a repo's beads on the board, or why they could not
// be read.
type Beads struct {
	Usage *pipeline.UsageReport
	Beads []pipeline.BoardBead
	Err   error
	// Line is the merge line as the dispatcher last saved it; nil: none.
	Line *pipeline.LineSnapshot
}

// Goals is one read of a repo's product brief and of the brief's goals the
// lead is asked whether they are done (pipeline.IdleGoals), each with why it
// could not be read. IdleErr is why the idle goals' own read failed; they
// are also unknown when the beads or the brief are.
type Goals struct {
	Brief    contract.Brief
	BriefErr error
	Idle     []contract.Goal
	IdleErr  error
}

// RepoBeads are one repo's beads and its brief's goals, the focus first, or
// why they could not be read. Idle are the ids of the goals the lead is
// asked whether they are done (Snapshot.Idle).
type RepoBeads struct {
	Usage *pipeline.UsageReport  `json:"usage,omitempty"`
	Name  string                 `json:"name"`
	Read  uint64                 `json:"read"`
	Goals []Goal                 `json:"goals"`
	Idle  []string               `json:"idle"`
	Beads []pipeline.BoardBead   `json:"beads"`
	Line  *pipeline.LineSnapshot `json:"line,omitempty"`
	Error string                 `json:"error,omitempty"`

	beadsErr, goalsErr error // of the last read of each
}

// Goal is one goal of a repo's brief, as the board names it.
type Goal struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

// withBeads is repo name once version's read of its beads answered b. What
// could not be read it takes from last, the repo as it was last read, and
// says why; the goals are last's, and so is why they could not be read.
func withBeads(name string, version uint64, b Beads, last RepoBeads) RepoBeads {
	rb := RepoBeads{Name: name, Read: version, Usage: b.Usage, Goals: last.Goals, Idle: last.Idle, Beads: b.Beads, Line: b.Line,
		beadsErr: b.Err, goalsErr: last.goalsErr}
	if b.Err != nil {
		rb.Beads = last.Beads
		rb.Read = last.Read
	}
	if rb.Beads == nil {
		rb.Beads = []pipeline.BoardBead{}
	}
	if rb.Goals == nil {
		rb.Goals = []Goal{}
	}
	if rb.Idle == nil {
		rb.Idle = []string{}
	}
	rb.Error = errText(rb.beadsErr, rb.goalsErr)
	return rb
}

// withGoals is rb once the read of its goals answered g. The goals it could
// not read stay as rb has them, and it says why.
func withGoals(rb RepoBeads, g Goals) RepoBeads {
	rb.goalsErr = errors.Join(g.BriefErr, g.IdleErr)
	rb.Error = errText(rb.beadsErr, rb.goalsErr)
	if g.BriefErr == nil {
		rb.Goals = []Goal{}
		for _, x := range g.Brief.Goals {
			rb.Goals = append(rb.Goals, Goal{ID: x.ID, Goal: x.Goal})
		}
	}
	if rb.beadsErr == nil && rb.goalsErr == nil {
		rb.Idle = []string{}
		for _, x := range g.Idle {
			rb.Idle = append(rb.Idle, x.ID)
		}
	}
	return rb
}

func errText(errs ...error) string {
	if err := errors.Join(errs...); err != nil {
		return err.Error()
	}
	return ""
}
