package pipeline

import (
	"reflect"
	"time"

	"github.com/ericschaal/factory/internal/github/ghtype"
)

// LineVersion is the stored format of a LineSnapshot; a reader skips a
// snapshot of another version.
const LineVersion = 1

// LineSnapshot is a repo's merge line as one tick decided it, for the board,
// which never asks GitHub itself.
type LineSnapshot struct {
	V          int       `json:"v"`
	Time       time.Time `json:"time"`
	AutoMerge  bool      `json:"autoMerge"`
	MergeQueue bool      `json:"mergeQueue"`
	// Held are the beads that could not be observed: the whole line waits.
	Held []string `json:"held,omitempty"`
	// Line is in merge order; Outside wait outside it because main is red.
	Line    []LineRow `json:"line"`
	Outside []LineRow `json:"outside"`
}

// LineRow is one PR of the line, with what the tick decided for it.
type LineRow struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	PR       int    `json:"pr"`
	URL      string `json:"url"`
	Approved bool   `json:"approved"`
	Main     string `json:"main"`
	CI       string `json:"ci"`
	Next     string `json:"next"`
	// Reason is the wait's own words, for Next StepWait and StepOutside.
	Reason string `json:"reason,omitempty"`
}

// LineRow.Main: where the PR head stands against the base branch.
const (
	MainCurrent  = "current"
	MainBehind   = "behind"
	MainUpdating = "updating" // a clean update from the base is in flight
)

// LineRow.CI: the PR's checks. CIMainRed: failed, and each failed check
// seen failing on main too.
const (
	CIPassed  = "pass"
	CIRunning = "running"
	CIFailed  = "fail"
	CIMainRed = "mainRed"
)

// LineRow.Next: the decision, from the Action's type.
const (
	StepMerge   = "merge"   // Merge
	StepQueue   = "queue"   // Enqueue: handed to GitHub's merge queue
	StepUpdate  = "update"  // UpdateBranch, or RestartChecks by an update
	StepRestart = "restart" // RestartChecks by an empty commit
	StepReady   = "ready"   // ReadyToMerge: auto-merge is off
	StepCI      = "ci"      // Wait on the PR's checks
	StepWait    = "wait"    // another Wait, in Reason
	StepBehind  = "behind"  // Wait behind the head of the line
	StepHeld    = "held"    // Wait: the line is held
	StepTriage  = "triage"  // CI failed at the head: being triaged
	StepLead    = "lead"    // Escalate: waits for the lead
	StepOutside = "outside" // waits outside the line, in Reason
	StepOther   = "other"   // another action the dispatcher takes on it
)

// SnapshotLine is the merge line MergeLine decided as actions from views,
// unobserved and p, at now.
func SnapshotLine(views []View, unobserved []string, actions map[string]Action, p Policy, now time.Time) LineSnapshot {
	s := LineSnapshot{V: LineVersion, Time: now, AutoMerge: p.AutoMerge, MergeQueue: p.MergeQueue,
		Line: []LineRow{}, Outside: []LineRow{}}
	if len(unobserved) > 0 {
		s.Held = append([]string(nil), unobserved...)
	}
	var line []View
	for _, v := range views {
		if v.PR == nil {
			continue
		}
		if _, before := beforeLine(v, p); !before {
			line = append(line, v)
			continue
		}
		w, isWait := Final(actions[v.Bead.ID]).(Wait)
		if _, red, ok := waitForMain(v, p.DefaultBranch); ok && isWait && v.CI.State == ghtype.CIFail {
			ci := CIFailed
			if red {
				ci = CIMainRed
			}
			r := lineRow(v, ci, StepOutside)
			r.Reason = w.Reason
			s.Outside = append(s.Outside, r)
		}
	}
	SortLine(line)
	for i, v := range line {
		ci := CIRunning
		switch v.CI.State {
		case ghtype.CIPass:
			ci = CIPassed
		case ghtype.CIFail:
			ci = CIFailed
		}
		r := lineRow(v, ci, "")
		r.Next, r.Reason = lineNext(v, i, Final(actions[v.Bead.ID]), len(s.Held) > 0, p)
		if r.Next == StepUpdate {
			r.Main = MainUpdating
		}
		s.Line = append(s.Line, r)
	}
	return s
}

func lineRow(v View, ci, next string) LineRow {
	m := MainCurrent
	switch {
	case v.BaseAhead:
		m = MainBehind
	case v.Approval.Updating(v.PR) && v.CI.State != ghtype.CIPass && v.CI.State != ghtype.CIFail:
		m = MainUpdating
	}
	return LineRow{ID: v.Bead.ID, Title: v.Bead.Title, PR: v.PR.Number, URL: v.PR.URL,
		Approved: v.Approval.Valid, Main: m, CI: ci, Next: next}
}

// lineNext is LineRow.Next and Reason for a, decided for v at index i of the
// line.
func lineNext(v View, i int, a Action, held bool, p Policy) (string, string) {
	switch x := a.(type) {
	case Merge:
		return StepMerge, ""
	case Enqueue:
		return StepQueue, ""
	case UpdateBranch:
		return StepUpdate, ""
	case ReadyToMerge:
		return StepReady, ""
	case Escalate:
		return StepLead, ""
	case RestartChecks:
		if x.Method == RestartUpdate {
			return StepUpdate, ""
		}
		return StepRestart, ""
	case Wait:
		switch {
		case held:
			return StepHeld, ""
		case i > 0 && !p.MergeQueue:
			return StepBehind, ""
		case v.CI.State != ghtype.CIPass && v.CI.State != ghtype.CIFail:
			return StepCI, ""
		}
		return StepWait, x.Reason
	case nil:
		return StepWait, ""
	}
	if v.CI.State == ghtype.CIFail {
		return StepTriage, ""
	}
	return StepOther, ""
}

// Valid reports whether s is a whole snapshot of this version: its time and
// both row lists set, as SnapshotLine makes it.
func (s LineSnapshot) Valid() bool {
	return s.V == LineVersion && !s.Time.IsZero() && s.Line != nil && s.Outside != nil
}

// Same reports whether s and o hold the same line, whatever their times.
func (s LineSnapshot) Same(o LineSnapshot) bool {
	s.Time, o.Time = time.Time{}, time.Time{}
	return reflect.DeepEqual(s, o)
}

// LineSnapshotDue reports whether next replaces last, the stored snapshot
// (nil: none): when the line changed, or to refresh its time once a minute.
func LineSnapshotDue(last *LineSnapshot, next LineSnapshot) bool {
	return last == nil || !last.Same(next) || next.Time.Sub(last.Time) >= time.Minute
}
