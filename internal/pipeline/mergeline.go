package pipeline

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// MergeLine decides every stage:merge bead at once. The beads form a line
// ordered by Approval.Since (first come, first merged). Only the head is
// updated and merged; the rest wait. The head is brought up to date whenever
// the base has commits it lacks, whatever the repo's branch rules, so its CI
// runs against the base it merges into. A PR with a clean update in flight
// keeps the head until it merges or fails. With GitHub's merge queue, every
// approved, green PR is handed to the queue, which keeps them fresh, or with
// auto-merge off waits for the lead. NextMerge decides, at now, when a merge
// or a hand-off to the queue is asked, and waitChecks how long a PR waits on
// checks with nothing running.
//
// Before a bead can take a place in the line, its own facts must hold:
// merged PRs are closed out, new code goes back through CI and review, and a
// conflict goes back to the author. A PR whose failed checks all fail on main
// too waits outside the line, so main's red does not hold it: a fix for main
// can still merge.
//
// unobserved are the stage:merge beads whose view could not be read this
// tick. Any of them may hold the head, so while there are some the whole
// line waits: nothing is merged, updated or handed to the queue, and a bead's
// own facts above are still acted on.
func MergeLine(views []View, unobserved []string, p Policy, now time.Time) map[string]Action {
	out := map[string]Action{}
	var line []View
	for _, v := range views {
		if a, ok := beforeLine(v, p); ok {
			out[v.Bead.ID] = a
		} else {
			line = append(line, v)
		}
	}
	if len(unobserved) > 0 {
		held := Wait{Reason: "merge line held: " + strings.Join(unobserved, ", ") + " could not be observed"}
		for _, v := range line {
			out[v.Bead.ID] = held
		}
		return out
	}
	SortLine(line)
	for i, v := range line {
		// CI passed after a flaky rerun at the head: the flake is confirmed.
		out[v.Bead.ID] = withFlakyFollowups(v, lineAction(v, i, p, now))
	}
	return out
}

// beforeLine is what v's own facts ask for before it can take a place in the
// line; ok is false when they hold and it joins the line.
func beforeLine(v View, p Policy) (a Action, ok bool) {
	if v.PR != nil && v.PR.State == ghtype.PROpen && (v.Approval.Reviewed == "" || !v.Approval.Valid) {
		// New code since the approval: CI first, then a new review,
		// even when the PR also conflicts.
		return Move{From: beadtype.StageMerge, To: beadtype.StageCI, Mode: runrec.ModeMerge,
			Handoff: "re-review: the PR head " + v.PR.HeadRefOid + " is not the approved head, nor a clean update of it",
			Event:   events.ReviewStale, Detail: "head changed since review → ci"}, true
	}
	if a := prPrelude(v, beadtype.StageMerge, p); a != nil {
		return a, true
	}
	if v.CI.State == ghtype.CIFail && waitsForMain(v, p) {
		// Red because main is: it waits outside the line, so the line
		// keeps moving and a fix for main can merge.
		return TriageCI(v, beadtype.StageMerge, p), true
	}
	return nil, false
}

// lineAction decides v at index i of the sorted line.
func lineAction(v View, i int, p Policy, now time.Time) Action {
	switch {
	case v.CI.State == ghtype.CIFail && (i == 0 || p.MergeQueue):
		return ciFailed(v, beadtype.StageMerge, p)
	case v.CI.State == ghtype.CIFail:
		return Wait{Reason: fmt.Sprintf("merge line position %d; CI is triaged at the head", i+1)}
	case p.MergeQueue:
		return queueAction(v, p, now)
	case i > 0:
		return Wait{Reason: fmt.Sprintf("merge line position %d", i+1)}
	}
	return headAction(v, p, now)
}

// queueAction decides v, whose CI has not failed, under GitHub's merge queue.
func queueAction(v View, p Policy, now time.Time) Action {
	switch {
	case v.CI.State != ghtype.CIPass:
		return waitChecks(v, Wait{Reason: "CI running"}, now)
	case !p.AutoMerge:
		return ReadyToMerge{Head: v.PR.HeadRefOid}
	}
	method := "merge"
	if len(p.MergeMethods) > 0 {
		method = p.MergeMethods[0]
	}
	return NextMerge(v, Enqueue{Method: method, Head: v.PR.HeadRefOid}, now)
}

// headAction decides v, whose CI has not failed, at the head of the line.
func headAction(v View, p Policy, now time.Time) Action {
	switch {
	case v.BaseAhead:
		return UpdateBranch{Head: v.PR.HeadRefOid}
	case v.CI.State != ghtype.CIPass:
		return waitChecks(v, Wait{Reason: "CI running at the head of the merge line"}, now)
	case p.AutoMerge && len(p.MergeMethods) > 0:
		return NextMerge(v, Merge{Method: p.MergeMethods[0], Head: v.PR.HeadRefOid}, now)
	}
	return ReadyToMerge{Head: v.PR.HeadRefOid}
}

// SortLine orders the line: a PR with a clean update in flight first, then by
// first merge verdict, then by bead id for a stable order.
func SortLine(line []View) {
	slices.SortStableFunc(line, func(a, b View) int {
		ua, ub := a.Approval.Updating(a.PR), b.Approval.Updating(b.PR)
		if ua != ub {
			if ua {
				return -1
			}
			return 1
		}
		return cmp.Or(a.Approval.Since.Compare(b.Approval.Since), strings.Compare(a.Bead.ID, b.Bead.ID))
	})
}

// Stuck returns the beads that have waited in the merge line longer than
// p.StuckAfter, measured from their first merge verdict.
func Stuck(views []View, p Policy, now time.Time) []View {
	var out []View
	for _, v := range views {
		if v.Bead.Stage() == beadtype.StageMerge && v.Approval.Valid && !v.Approval.Since.IsZero() &&
			now.Sub(v.Approval.Since) > p.StuckAfter {
			out = append(out, v)
		}
	}
	return out
}
