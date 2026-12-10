// Package pipeline is the dispatcher's judgment, as pure functions. Each tick
// the dispatcher observes every pipeline bead once (a View), asks this package
// what to do with it (an Action), then carries the actions out. Nothing here
// touches bd, git or GitHub, so every rule is tested with plain data.
//
// The pieces:
//
//   - Decide: one bead's next step at stage implement, changes, review or ci.
//   - MergeLine: the beads at stage:merge as one first-come line; only its
//     head is brought up to date and merged.
//   - Schedule: which Start actions run now, under the caps and the area rule.
//   - Classify: what a finished run's outcome means for its bead.
//
// "Approved" is never stored. It is derived from the bead's state and git: the
// latest review of the PR said merge, at a head the PR still has, or at a
// head that the current one only brings up to date with the base branch.
package pipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// View is everything the dispatcher knows about one bead this tick.
type View struct {
	Bead  *beadtype.Bead
	State State      // what the bead's records say
	PR    *ghtype.PR // nil: the bead has no PR
	CI    ghtype.CI  // the PR's checks on its current head
	// Main is the checks at the default branch's head, read once per repo
	// per tick: a check that fails there is not the PR's to fix. State ""
	// means they were not read.
	Main ghtype.CI
	// MainAge is the age of main's head (MainHeadAge): from when the
	// dispatcher first saw it at the head, or from its commit if that is
	// later, by the dispatcher's clock.
	MainAge  time.Duration
	Approval Approval
	// Observed at stage merge, at stage ci when the PR head has no checks,
	// and at stage ci or review when CI failed:
	// BaseAhead: the base branch has commits the PR head lacks.
	// HeadAt: the committer date of the PR head.
	BaseAhead bool
	HeadAt    time.Time
	// CILogs is the end of the failed jobs' logs of each workflow run, by
	// run id, read once per failed head at stages ci, review and merge.
	CILogs map[int64]string
	// Now is the dispatcher's clock when the bead was observed.
	Now time.Time
	// Paused are the usage limits in force, by scope, and LastStart is when
	// each model (a pinned id) last started a run: what PickModel reads.
	Paused    map[string]config.Limit
	LastStart map[string]time.Time
}

// Approval is the review state of the bead's current PR.
type Approval struct {
	// Reviewed is the head the latest review of this PR approved (verdict
	// merge); "" if the latest review did not approve.
	Reviewed string
	// Since is the time of the first merge verdict on this PR: its place in
	// the merge line. A PR sent back and approved again keeps it.
	Since time.Time
	// Valid: the PR head is Reviewed, or a clean update of it (its tree is
	// exactly Reviewed merged with the base, no conflict). Computed with git.
	Valid bool
}

// Updating reports whether a clean update of the reviewed head is in flight:
// the approval holds, but the head moved. Such a PR stays at the head of the
// merge line until it merges or fails, so it cannot be overtaken mid-update.
func (a Approval) Updating(pr *ghtype.PR) bool {
	return a.Valid && pr != nil && a.Reviewed != "" && pr.HeadRefOid != a.Reviewed
}

// Policy is the per-repo configuration the rules read.
type Policy struct {
	Models        config.Models
	DefaultBranch string
	AutoMerge     bool
	MergeQueue    bool     // the branch has GitHub's merge queue
	MergeMethods  []string // accepted methods, preferred first
	StuckAfter    time.Duration
	// Backends are the providers the dispatcher has an agent backend for.
	Backends map[string]bool
}

// Action is what to do with one bead. The concrete types are below.
type Action interface{ action() }

// Wait: nothing to do this tick.
type Wait struct{ Reason string }

// Start: claim the bead and start a run.
type Start struct {
	Skill   string // runrec.SkillImplement or runrec.SkillReview
	Mode    string // ModeNew, ModeChanges or ModeReview from contract
	Model   string
	Session string // to resume; "" starts fresh
}

// Move: change the bead's stage. A non-empty Handoff writes a dispatcher run
// record first, so the next run knows why.
type Move struct {
	From, To string
	Mode     string // dispatcher record mode
	Handoff  string
	Event    string // event to log, "" for none
	Detail   string
}

// Escalate: block the bead with needs-human and ask the lead this question.
type Escalate struct {
	Mode     string
	Question *contract.Question
	Handoff  string
}

// HandUp: label the bead tier:advanced and leave it at Stage, so its next
// implement run starts on the advanced models.
type HandUp struct{ Stage string }

// Reshape: send the bead back to Shaping for refinement, taking off Stage,
// refined and approved:<risk> labels and commenting Reason.
type Reshape struct {
	Stage  string
	Reason string
}

// Close: close the bead with Reason, without opening a PR, and log
// bead.closed with Detail: the base branch already does what it asks, or its
// bug cannot be reproduced.
type Close struct {
	Reason string
	Detail string
}

// PostMerge: the PR merged; close the bead and clean up.
type PostMerge struct{}

// Drop: drop the bead for Reason: the PR was closed without merging, or the
// lead asked for it. To undo, restore the branch, reopen the PR, then bd reopen.
type Drop struct{ Reason string }

// UpdateBranch: bring the PR up to date with the base branch on GitHub.
// Reason, when set, is logged as the event detail instead of the merge
// line's default.
type UpdateBranch struct {
	Head   string
	Reason string
}

// Merge: merge the PR, only at this head.
type Merge struct {
	Method string
	Head   string
}

// Enqueue: hand the PR to GitHub's merge queue. Not yet tested against a
// real merge queue.
type Enqueue struct{ Head string }

// ReadyToMerge: auto-merge is off; the PR waits for the lead's merge.
type ReadyToMerge struct{ Head string }

func (Wait) action()         {}
func (Start) action()        {}
func (Move) action()         {}
func (Escalate) action()     {}
func (HandUp) action()       {}
func (Reshape) action()      {}
func (Close) action()        {}
func (PostMerge) action()    {}
func (Drop) action()         {}
func (UpdateBranch) action() {}
func (Merge) action()        {}
func (Enqueue) action()      {}
func (ReadyToMerge) action() {}

// UpdateHandoff is the record the author reads when the branch conflicts
// with the base branch. implement-bead's changes mode keys on this wording.
func UpdateHandoff(base string) string {
	return fmt.Sprintf("update from %s: the branch conflicts with %s. Merge origin/%s into it, resolve the conflicts, run the checks and push.", base, base, base)
}

// Decide returns the next step for a bead at stage implement, changes, review
// or ci. It is not called for beads a run holds, or for stage:merge.
func Decide(v View, p Policy) Action {
	b := v.Bead
	if v.PR != nil && v.PR.State == ghtype.PRMerged {
		return PostMerge{}
	}
	switch b.Stage() {
	case beadtype.StageImplement:
		if a := labelWithoutBackend(v, p.Backends); a != nil {
			return a
		}
		if st := resumable(v, p.Backends); st != nil {
			return Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: st.Model, Session: st.Session}
		}
		model, ok := ImplementModel(v, p.Models)
		if !ok {
			return Wait{Reason: allPaused}
		}
		return Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: model}
	case beadtype.StageChanges:
		if a := labelWithoutBackend(v, p.Backends); a != nil {
			return a
		}
		model, session, ok := ChangesRun(v, p)
		if !ok {
			return Wait{Reason: allPaused}
		}
		return Start{Skill: runrec.SkillImplement, Mode: contract.ModeChanges, Model: model, Session: session}
	case beadtype.StageReview:
		if a := prPrelude(v, beadtype.StageReview, p); a != nil {
			return a
		}
		// The review starts on green CI at the current head, so the reviewer
		// never judges CI: red goes to triage, running goes back to wait.
		switch v.CI.State {
		case ghtype.CIFail:
			return ciFailed(v, beadtype.StageReview, p)
		case ghtype.CIPending:
			return Move{From: beadtype.StageReview, To: beadtype.StageCI, Event: events.CIPending, Detail: "CI running at the head → ci"}
		}
		model, ok := ReviewModel(v, p.Models)
		if !ok {
			return Wait{Reason: allPaused}
		}
		return Start{Skill: runrec.SkillReview, Mode: contract.ModeReview, Model: model}
	case beadtype.StageCI:
		if a := prPrelude(v, beadtype.StageCI, p); a != nil {
			return a
		}
		switch v.CI.State {
		case ghtype.CIFail:
			return ciFailed(v, beadtype.StageCI, p)
		case ghtype.CIPass:
			return withFlakyFollowups(v, Move{From: beadtype.StageCI, To: beadtype.StageReview, Event: events.CIPassed, Detail: "→ review"})
		}
		return Wait{Reason: "CI running"}
	}
	return Wait{Reason: "no stage the dispatcher acts on"}
}

// prPrelude handles a PR that cannot stay at stage: missing, merged, closed,
// or conflicting with the base branch. A missing PR sends the bead back to
// stage:implement, where a new run opens it; only when that already happened
// since the lead's latest comment is the lead asked, so the lead's answer
// sends it back once more.
func prPrelude(v View, stage string, p Policy) Action {
	if v.PR == nil {
		if !v.State.NoPR {
			return Move{From: stage, To: beadtype.StageImplement, Mode: runrec.ModeNoPR,
				Handoff: "no PR found at " + stage + ": back to implement, so a new run opens it",
				Event:   events.PRMissing, Detail: "no PR at " + stage + " → implement"}
		}
		return Escalate{Mode: runrec.ModeNoPR, Handoff: "no PR found at " + stage + " again",
			Question: &contract.Question{
				Proposal: "I'll send it back to be built once more, since its pull request is missing a second time.",
				Ask:      "The bead is at " + stage + " but has no PR, again after a new implement run.",
				Options: []contract.Option{
					{Choice: "Send it back to stage:implement once more", Consequence: "a new run opens the PR; the branch's work is kept if it was pushed."},
					{Choice: "Open the PR for the bead's branch by hand, then answer", Consequence: "the bead goes on from " + stage + ".", Lead: contract.LeadActs},
				},
				Pick: "A", Why: "it needs nothing from you, and a run that opens the PR is the normal path."}}
	}
	if a := WaitingPR(v.PR); a != nil {
		return a
	}
	if conflicting(v.PR) {
		return toChanges(stage, runrec.ModeUpdate, UpdateHandoff(p.DefaultBranch), "conflicts with "+p.DefaultBranch)
	}
	return nil
}

// WaitingPR decides for a blocked bead past implement, waiting on the lead
// or held by them: a PR merged or closed meanwhile closes it out the
// same way as at any other stage; otherwise it keeps waiting, so nil.
func WaitingPR(pr *ghtype.PR) Action {
	switch {
	case pr == nil:
		return nil
	case pr.State == ghtype.PRMerged:
		return PostMerge{}
	case pr.State == ghtype.PRClosed:
		return closedDrop(pr)
	}
	return nil
}

// closedDrop: closing the PR is a drop. To undo, restore the branch, reopen
// the PR, then bd reopen.
func closedDrop(pr *ghtype.PR) Drop {
	return Drop{Reason: "PR " + pr.URL + " was closed without merging"}
}

func conflicting(pr *ghtype.PR) bool { return pr != nil && pr.Mergeable == ghtype.MergeableConflicting }

func toChanges(from, mode, handoff, detail string) Move {
	ev := events.CIFailed
	if mode == runrec.ModeUpdate {
		ev = events.PRConflict
	}
	if detail == "" {
		detail = "→ changes"
	} else {
		detail += " → changes"
	}
	return Move{From: from, To: beadtype.StageChanges, Mode: mode, Handoff: handoff, Event: ev, Detail: detail}
}

func ciHandoff(ci ghtype.CI) string {
	var parts []string
	for _, c := range ci.Failed {
		parts = append(parts, fmt.Sprintf("%s (%s)", c.Label(), c.Link()))
	}
	return "CI failed: " + strings.Join(parts, ", ") + ". Read the failing logs with `gh run view --log-failed`, fix and push."
}

// ReviewApproval reads the approval facts that the bead's state keeps for
// a PR: the latest review's approved head, and the first merge verdict. Valid
// is left for the caller, which needs git to decide it.
func ReviewApproval(s State, prURL string) Approval {
	r := s.ReviewOf(prURL)
	a := Approval{Since: r.Since}
	if prURL != "" && r.Verdict == contract.VerdictMerge {
		a.Reviewed = r.Head
	}
	return a
}
