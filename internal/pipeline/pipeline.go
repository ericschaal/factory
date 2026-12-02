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
// "Approved" is never stored. It is derived from the run records and git: the
// latest review of the PR said merge, at a head the PR still has, or at a
// head that the current one only brings up to date with the base branch.
package pipeline

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/runrec"
)

// View is everything the dispatcher knows about one bead this tick.
type View struct {
	Bead    *beads.Bead
	History *runrec.History
	PR      *github.PR // nil: the bead has no PR
	CI      github.CI  // the PR's checks on its current head
	// Main is the checks at the default branch's head, read once per repo
	// per tick: a check that fails there is not the PR's to fix. State ""
	// means they were not read.
	Main github.CI
	// Behind: the base branch has commits the PR lacks, and the repo requires
	// PRs to be up to date before they merge.
	Behind   bool
	Approval Approval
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
func (a Approval) Updating(pr *github.PR) bool {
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
}

// Action is what to do with one bead. The concrete types are below.
type Action interface{ action() }

// Wait: nothing to do this tick.
type Wait struct{ Reason string }

// Start: claim the bead and start a run.
type Start struct {
	Skill   string // runrec.SkillImplement or runrec.SkillReview
	Mode    string // new, changes, review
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

// PostMerge: the PR merged; close the bead and clean up.
type PostMerge struct{}

// Drop: the PR was closed without merging, so the bead is dropped: the same
// drop as the lead's /drop. To undo, restore the branch, reopen the PR, then bd reopen.
type Drop struct{ Reason string }

// UpdateBranch: bring the PR up to date with the base branch on GitHub.
type UpdateBranch struct{ Head string }

// Merge: merge the PR, only at this head.
type Merge struct {
	Method string
	Head   string
}

// Enqueue: hand the PR to GitHub's merge queue.
type Enqueue struct{ Head string }

// ReadyToMerge: auto-merge is off; the PR waits for Eric's merge.
type ReadyToMerge struct{ Head string }

func (Wait) action()         {}
func (Start) action()        {}
func (Move) action()         {}
func (Escalate) action()     {}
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
	if v.PR != nil && v.PR.State == "MERGED" {
		return PostMerge{}
	}
	switch b.Stage() {
	case beads.StageImplement:
		return Start{Skill: runrec.SkillImplement, Mode: "new", Model: ImplementModel(b, v.History, p.Models)}
	case beads.StageChanges:
		if a := v.History.Author(); a != nil && a.Model() != "" && a.Model() != "none" {
			return Start{Skill: runrec.SkillImplement, Mode: "changes", Model: a.Model(), Session: ResumeSession(v.History)}
		}
		return Start{Skill: runrec.SkillImplement, Mode: "changes", Model: ImplementModel(b, v.History, p.Models)}
	case beads.StageReview:
		if a := prProblem(v, beads.StageReview); a != nil {
			return a
		}
		if conflicting(v.PR) {
			return toChanges(beads.StageReview, p.DefaultBranch, runrec.ModeUpdate, UpdateHandoff(p.DefaultBranch), "conflicts with "+p.DefaultBranch)
		}
		// The review starts on green CI at the current head, so the reviewer
		// never judges CI: red goes to triage, running goes back to wait.
		switch v.CI.State {
		case "fail":
			return ciFailed(v, beads.StageReview, p)
		case "pending":
			return Move{From: beads.StageReview, To: beads.StageCI, Event: "ci.pending", Detail: "CI running at the head → ci"}
		}
		return Start{Skill: runrec.SkillReview, Mode: "review", Model: ReviewModel(p.Models)}
	case beads.StageCI:
		if a := prProblem(v, beads.StageCI); a != nil {
			return a
		}
		if conflicting(v.PR) {
			return toChanges(beads.StageCI, p.DefaultBranch, runrec.ModeUpdate, UpdateHandoff(p.DefaultBranch), "conflicts with "+p.DefaultBranch)
		}
		switch v.CI.State {
		case "fail":
			return ciFailed(v, beads.StageCI, p)
		case "pass":
			return withFlakyFollowups(v, Move{From: beads.StageCI, To: beads.StageReview, Event: "ci.passed", Detail: "→ review"})
		}
		return Wait{Reason: "CI running"}
	}
	return Wait{Reason: "no stage the dispatcher acts on"}
}

// prProblem handles a missing or closed PR at a stage that needs one. A
// missing PR sends the bead back to stage:implement, where a new run opens
// it; only when that already happened since the lead's latest comment is the
// lead asked, so the lead's answer sends it back once more.
func prProblem(v View, stage string) Action {
	if v.PR == nil {
		if !sentBackForNoPR(v.History.SinceLead()) {
			return Move{From: stage, To: beads.StageImplement, Mode: runrec.ModeNoPR,
				Handoff: "no PR found at " + stage + ": back to implement, so a new run opens it",
				Event:   "pr.missing", Detail: "no PR at " + stage + " → implement"}
		}
		return Escalate{Mode: runrec.ModeNoPR, Handoff: "no PR found at " + stage + " again",
			Question: question(
				"The bead is at "+stage+" but has no PR, again after a new implement run. What should happen?",
				"A, because a PR opened by hand keeps the work.",
				"Open the PR for the bead's branch by hand, then answer: the bead goes on from "+stage+".",
				"Answer as it is: the bead goes back to stage:implement once more.")}
	}
	if v.PR.State == "CLOSED" {
		// Closing the PR is a drop. To undo, restore the branch, reopen the PR, then bd reopen.
		return Drop{Reason: "PR " + v.PR.URL + " was closed without merging"}
	}
	return nil
}

// sentBackForNoPR reports whether the dispatcher already sent the bead back
// to implement for a missing PR in h.
func sentBackForNoPR(h *runrec.History) bool {
	return h != nil && h.Latest(func(r *runrec.Record) bool {
		return r.Skill() == runrec.SkillDispatch && r.Mode() == runrec.ModeNoPR && r.Outcome() == beads.StageImplement
	}) != nil
}

func conflicting(pr *github.PR) bool { return pr != nil && pr.Mergeable == "CONFLICTING" }

func toChanges(from, base, mode, handoff, detail string) Move {
	ev := "ci.failed"
	if mode == runrec.ModeUpdate {
		ev = "pr.conflict"
	}
	if detail == "" {
		detail = "→ changes"
	} else {
		detail += " → changes"
	}
	return Move{From: from, To: beads.StageChanges, Mode: mode, Handoff: handoff, Event: ev, Detail: detail}
}

func ciHandoff(ci github.CI) string {
	var parts []string
	for _, c := range ci.Failed {
		parts = append(parts, fmt.Sprintf("%s (%s)", c.Label(), c.Link()))
	}
	return "CI failed: " + strings.Join(parts, ", ") + ". Read the failing logs with `gh run view --log-failed`, fix and push."
}

// question builds a question block. Dropping the bead is never an option:
// every escalation message has a Drop button.
func question(q, pick string, options ...string) *contract.Question {
	return contract.NewQuestion(q, pick, options...)
}

// ImplementModel picks the implementer: the bead's model: label, else the
// retry model after a failed run or for a size:m bead, else the default.
func ImplementModel(b *beads.Bead, h *runrec.History, m config.Models) string {
	if o := b.ModelOverride(); o != "" {
		return o
	}
	if b.Has("size:m") || (h != nil && h.RecentFailures() > 0) {
		return m.ImplementRetry
	}
	return m.Implement
}

// ReviewModel is the first review model. It may be the author's model: the
// review always runs in a fresh session, which is what keeps it independent.
func ReviewModel(m config.Models) string {
	if len(m.Review) == 0 {
		return config.DefaultRepo().Models.Review[0]
	}
	return m.Review[0]
}

// ---- merge line ----

// MergeLine decides every stage:merge bead at once. The beads form a line
// ordered by Approval.Since (first come, first merged). Only the head is
// updated and merged; the rest wait. A PR with a clean update in flight
// keeps the head until it merges or fails. With GitHub's merge queue, every
// approved, green PR is handed to the queue, which keeps them fresh.
//
// Before a bead can take a place in the line, its own facts must hold:
// merged PRs are closed out, new code goes back through CI and review, and a
// conflict goes back to the author. A PR whose failed checks all fail on main
// too waits outside the line, so main's red does not hold it: a fix for main
// can still merge.
func MergeLine(views []View, p Policy) map[string]Action {
	out := map[string]Action{}
	var line []View
	for _, v := range views {
		id := v.Bead.ID
		switch {
		case v.PR != nil && v.PR.State == "MERGED":
			out[id] = PostMerge{}
		case prProblem(v, beads.StageMerge) != nil:
			out[id] = prProblem(v, beads.StageMerge)
		case v.Approval.Reviewed == "" || !v.Approval.Valid:
			// New code since the approval: CI first, then a new review.
			out[id] = Move{From: beads.StageMerge, To: beads.StageCI, Mode: runrec.ModeMerge,
				Handoff: "re-review: the PR head " + v.PR.HeadRefOid + " is not the approved head, nor a clean update of it",
				Event:   "review.stale", Detail: "head changed since review → ci"}
		case conflicting(v.PR):
			out[id] = toChanges(beads.StageMerge, p.DefaultBranch, runrec.ModeUpdate, UpdateHandoff(p.DefaultBranch), "conflicts with "+p.DefaultBranch)
		case v.CI.State == "fail" && waitsForMain(v, p):
			// Red because main is: it waits outside the line, so the line
			// keeps moving and a fix for main can merge.
			out[id] = TriageCI(v, beads.StageMerge, p)
		default:
			line = append(line, v)
		}
	}
	SortLine(line)
	for i, v := range line {
		id := v.Bead.ID
		if v.CI.State == "fail" {
			if i == 0 || p.MergeQueue {
				out[id] = ciFailed(v, beads.StageMerge, p)
			} else {
				out[id] = Wait{Reason: fmt.Sprintf("merge line position %d; CI is triaged at the head", i+1)}
			}
			continue
		}
		if p.MergeQueue {
			if v.CI.State == "pass" {
				out[id] = Enqueue{Head: v.PR.HeadRefOid}
			} else {
				out[id] = Wait{Reason: "CI running"}
			}
			continue
		}
		if i > 0 {
			out[id] = Wait{Reason: fmt.Sprintf("merge line position %d", i+1)}
			continue
		}
		switch {
		case v.Behind:
			out[id] = UpdateBranch{Head: v.PR.HeadRefOid}
		case v.CI.State != "pass":
			out[id] = Wait{Reason: "CI running at the head of the merge line"}
		case p.AutoMerge && len(p.MergeMethods) > 0:
			out[id] = Merge{Method: p.MergeMethods[0], Head: v.PR.HeadRefOid}
		default:
			out[id] = ReadyToMerge{Head: v.PR.HeadRefOid}
		}
	}
	// CI passed after a flaky rerun at the head: the flake is confirmed.
	for _, v := range line {
		out[v.Bead.ID] = withFlakyFollowups(v, out[v.Bead.ID])
	}
	return out
}

// SortLine orders the line: a PR with a clean update in flight first, then by
// first merge verdict, then by bead id for a stable order.
func SortLine(line []View) {
	sort.SliceStable(line, func(i, j int) bool {
		ui, uj := line[i].Approval.Updating(line[i].PR), line[j].Approval.Updating(line[j].PR)
		if ui != uj {
			return ui
		}
		si, sj := line[i].Approval.Since, line[j].Approval.Since
		if !si.Equal(sj) {
			return si.Before(sj)
		}
		return line[i].Bead.ID < line[j].Bead.ID
	})
}

// Stuck returns the beads that have waited in the merge line longer than
// p.StuckAfter, measured from their first merge verdict.
func Stuck(views []View, p Policy, now time.Time) []View {
	var out []View
	for _, v := range views {
		if v.Bead.Stage() == beads.StageMerge && v.Approval.Valid && !v.Approval.Since.IsZero() &&
			now.Sub(v.Approval.Since) > p.StuckAfter {
			out = append(out, v)
		}
	}
	return out
}

// ReviewApproval reads the approval facts that come from the run records for
// a PR: the latest review's approved head, and the first merge verdict. Valid
// is left for the caller, which needs git to decide it.
func ReviewApproval(h *runrec.History, prURL string) Approval {
	var a Approval
	if prURL == "" {
		return a
	}
	samePR := func(r *runrec.Record) bool { return r.Skill() == runrec.SkillReview && r.PR() == prURL }
	for _, r := range h.Records {
		if r != nil && samePR(r) && r.Verdict() == "merge" {
			a.Since = r.Created
			break
		}
	}
	if latest := h.Latest(func(r *runrec.Record) bool { return samePR(r) && r.Verdict() != "none" }); latest != nil && latest.Verdict() == "merge" {
		a.Reviewed = latest.Head()
	}
	return a
}
