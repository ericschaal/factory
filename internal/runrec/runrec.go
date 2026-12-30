// Package runrec is a run record: what one run, or one dispatcher step, did
// to a bead. pipeline.Step folds it into the bead's state, and the
// dispatcher leaves it on the bead as a comment in plain words, for people
// (docs/dispatcher.md).
package runrec

import (
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/contract"
)

// Skill values. Dispatcher is the dispatcher's own record (crash, timeout,
// interruption, CI result, merge-gate result).
const (
	SkillImplement = "implement-bead"
	SkillReview    = "review-pr"
	SkillPlan      = "plan-beads"
	SkillRefine    = "refine-backlog"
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
	ModeMergeTry    = "merge-try"   // a merge asked at a head left the PR open
	ModeStalled     = "stalled"     // checks stopped reporting at a PR head: CI restarted, or escalated
	ModeUpdate      = "update"      // the PR conflicts with the base branch: the author merges it in
	ModeNoPR        = "no-pr"       // a bead past implement had no PR: sent back to implement
	ModeModel       = "model"       // the bead's model: label has no agent backend: escalated
	ModeFound       = "found"       // CI passed after a flaky rerun: beads found to file
	ModeFiled       = "filed"       // beads found earlier were filed
	ModeReplan      = "replan"      // the planner could not replan a bead with the lead's answers
	ModeQueued      = "queued"      // an earlier queue gave the bead its place; no longer written
)

// Doc is a record.
type Doc struct {
	Run      string             `json:"run"`
	Skill    string             `json:"skill"`
	Mode     string             `json:"mode"`
	Model    string             `json:"model"`
	Session  string             `json:"session"`
	Started  time.Time          `json:"started"`
	Ended    time.Time          `json:"ended"`
	Outcome  string             `json:"outcome"`
	PR       string             `json:"pr"`
	Head     string             `json:"head"`
	Handoff  string             `json:"handoff"`
	Question *contract.Question `json:"question,omitempty"`
	// Planning are the questions a plan record leaves the bead asking the
	// lead before it can be ready; none once it is.
	Planning []contract.Question `json:"planning,omitempty"`
	// Covered are the risks the spec a plan or refinement record wrote has
	// as covered by the bead's goal.
	Covered   []contract.Covered     `json:"covered,omitempty"`
	Review    *contract.ReviewRecord `json:"review,omitempty"`
	Implement *contract.Implement    `json:"implement,omitempty"`
	Rerun     *Rerun                 `json:"rerun,omitempty"`
	MergeTry  *MergeTry              `json:"merge_try,omitempty"`
	// Infra marks an interruption by the container runtime.
	Infra bool `json:"infra,omitempty"`
	// Found are the beads found to file (mode found), or those filed (mode
	// filed).
	Found []Bead `json:"found,omitempty"`
	// Discovered are the beads an implement run discovered that the
	// dispatcher filed, by the title the run gave.
	Discovered []Filed `json:"discovered,omitempty"`

	ObservedPaths []string `json:"observed_paths,omitempty"`
}

// Filed is a bead the dispatcher filed: the title it was filed under, and
// its id.
type Filed struct {
	Title string `json:"title"`
	ID    string `json:"id"`
}

// Bead is a bead the dispatcher files.
type Bead struct {
	Title          string `json:"title"`
	Type           string `json:"type"`
	Priority       int    `json:"priority"`
	Description    string `json:"description"`
	DiscoveredFrom string `json:"discovered_from,omitempty"`
}

// Rerun is what a rerun record keeps: why, and which checks.
type Rerun struct {
	Kind   string   `json:"kind"` // infra or flaky
	Checks []string `json:"checks"`
	Links  []string `json:"links,omitempty"` // each check's failed job, in the same order
}

// MergeTry is what a merge-try record keeps: how the merge was asked, and
// GitHub's refusal, "" when GitHub accepted it.
type MergeTry struct {
	Method  string `json:"method"`
	Refused string `json:"refused,omitempty"`
}

// RunPrefix starts the id of every factory run, and the bd actor of every
// factory run and of the dispatcher itself.
const RunPrefix = "factory-"

// WritesSpec reports whether the record is of a plan or a refinement move
// that wrote the bead's spec, and with it the risks its goal covers.
func (d Doc) WritesSpec() bool {
	switch d.Skill {
	case SkillPlan:
		// "groom" is the mode of plan records written before it was
		// renamed "change".
		return d.Mode == "plan" || d.Mode == "change" || d.Mode == "groom"
	case SkillRefine:
		return d.Mode == "ready" || d.Mode == "update"
	}
	return false
}

// Write builds a record. Skill defaults to the dispatcher's own.
type Write struct {
	Run, Skill, Mode, Model, Session, Outcome, PR, Head, Handoff string
	Started, Ended                                               time.Time
	ObservedPaths                                                []string
	Question                                                     *contract.Question
	Planning                                                     []contract.Question
	Covered                                                      []contract.Covered
	Review                                                       *contract.ReviewRecord
	Implement                                                    *contract.Implement
	Rerun                                                        *Rerun
	MergeTry                                                     *MergeTry
	Found                                                        []Bead
	Discovered                                                   []Filed
	Infra                                                        bool
}

// Doc is the record's document.
func (w Write) Doc() Doc {
	d := Doc{Run: w.Run, Skill: w.Skill, Mode: w.Mode, Model: w.Model, Session: w.Session,
		Started: w.Started.UTC().Truncate(time.Second), Ended: w.Ended.UTC().Truncate(time.Second),
		Outcome: w.Outcome, PR: w.PR, Head: w.Head, ObservedPaths: w.ObservedPaths, Handoff: strings.TrimSpace(w.Handoff),
		Question: w.Question, Planning: w.Planning, Covered: w.Covered, Review: w.Review, Implement: w.Implement, Rerun: w.Rerun, MergeTry: w.MergeTry, Found: w.Found, Discovered: w.Discovered, Infra: w.Infra}
	if d.Skill == "" {
		d.Skill = SkillDispatch
	}
	return d
}

// String is the record in plain words: the comment it leaves on the bead,
// for people. No code reads it; the bead's state is in its metadata.
func (w Write) String() string {
	d := w.Doc()
	var b strings.Builder
	b.WriteString(headline(d))
	if o := d.Outcome; o != "" && o != d.Mode {
		b.WriteString(" → " + o)
	}
	b.WriteString("\n")
	if h := d.Handoff; h != "" {
		b.WriteString("\n" + h + "\n")
	}
	for _, l := range contract.CoveredLines(d.Covered) {
		b.WriteString("\nNo yes needed: " + l + ".\n")
	}
	if d.Question != nil {
		b.WriteString("\n" + d.Question.Text() + "\n")
	}
	b.WriteString("\n")
	if d.PR != "" {
		fmt.Fprintf(&b, "PR %s", d.PR)
		if d.Head != "" {
			fmt.Fprintf(&b, " at %.12s", d.Head)
		}
		b.WriteString(". ")
	}
	fmt.Fprintf(&b, "Run %s", d.Run)
	if d.Model != "" {
		fmt.Fprintf(&b, " (%s)", d.Model)
	}
	b.WriteString(".\n")
	return b.String()
}

// headline says what happened in a few words.
func headline(d Doc) string {
	switch d.Skill {
	case SkillImplement:
		return "Implement run (" + d.Mode + ")"
	case SkillReview:
		if d.Review != nil {
			return fmt.Sprintf("Review, round %d: %s", d.Review.Round, d.Review.Verdict)
		}
		return "Review"
	case SkillPlan:
		return "Product owner (" + d.Mode + ")"
	case SkillRefine:
		return "Backlog refinement (" + d.Mode + ")"
	}
	switch d.Mode {
	case ModeCrash:
		return "The run ended without a result"
	case ModeTimeout:
		return "The run was stopped at the timeout"
	case ModeReplan:
		return "Replanning failed"
	case ModeInterrupted:
		return "The run was interrupted"
	case ModeCI:
		return "CI"
	case ModeUpdate:
		return "Conflicts with the base branch"
	case ModeMerge:
		return "Merge line"
	case ModeNoPR:
		return "No PR"
	case ModeModel:
		return "No agent backend for the model"
	case ModeMergeTry:
		if d.MergeTry != nil && d.MergeTry.Refused != "" {
			return "GitHub refused the merge (" + d.MergeTry.Method + ")"
		}
		return "GitHub accepted the merge; the PR is still open"
	case ModeStalled:
		return "Checks stopped reporting"
	case ModeQueued:
		return "Took its place in the queue"
	case ModeFound:
		return "Found beads to file: " + titles(d.Found)
	case ModeFiled:
		return "Filed beads: " + titles(d.Found)
	case ModeRerun:
		if d.Rerun != nil {
			return fmt.Sprintf("Reran CI jobs (%s): %s", d.Rerun.Kind, strings.Join(d.Rerun.Checks, ", "))
		}
		return "Reran CI jobs"
	}
	return "Dispatcher: " + d.Mode
}

func titles(bs []Bead) string {
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, b.Title)
	}
	return strings.Join(out, ", ")
}
