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
		id := v.Bead.ID
		if v.PR != nil && v.PR.State == ghtype.PROpen && (v.Approval.Reviewed == "" || !v.Approval.Valid) {
			// New code since the approval: CI first, then a new review,
			// even when the PR also conflicts.
			out[id] = Move{From: beadtype.StageMerge, To: beadtype.StageCI, Mode: runrec.ModeMerge,
				Handoff: "re-review: the PR head " + v.PR.HeadRefOid + " is not the approved head, nor a clean update of it",
				Event:   events.ReviewStale, Detail: "head changed since review → ci"}
			continue
		}
		if a := prPrelude(v, beadtype.StageMerge, p); a != nil {
			out[id] = a
			continue
		}
		switch {
		case v.CI.State == ghtype.CIFail && waitsForMain(v, p):
			// Red because main is: it waits outside the line, so the line
			// keeps moving and a fix for main can merge.
			out[id] = TriageCI(v, beadtype.StageMerge, p)
		default:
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
		id := v.Bead.ID
		if v.CI.State == ghtype.CIFail {
			if i == 0 || p.MergeQueue {
				out[id] = ciFailed(v, beadtype.StageMerge, p)
			} else {
				out[id] = Wait{Reason: fmt.Sprintf("merge line position %d; CI is triaged at the head", i+1)}
			}
			continue
		}
		if p.MergeQueue {
			switch {
			case v.CI.State != ghtype.CIPass:
				out[id] = waitChecks(v, Wait{Reason: "CI running"}, now)
			case !p.AutoMerge:
				out[id] = ReadyToMerge{Head: v.PR.HeadRefOid}
			default:
				out[id] = NextMerge(v, Enqueue{Head: v.PR.HeadRefOid}, now)
			}
			continue
		}
		if i > 0 {
			out[id] = Wait{Reason: fmt.Sprintf("merge line position %d", i+1)}
			continue
		}
		switch {
		case v.BaseAhead:
			out[id] = UpdateBranch{Head: v.PR.HeadRefOid}
		case v.CI.State != ghtype.CIPass:
			out[id] = waitChecks(v, Wait{Reason: "CI running at the head of the merge line"}, now)
		case p.AutoMerge && len(p.MergeMethods) > 0:
			out[id] = NextMerge(v, Merge{Method: p.MergeMethods[0], Head: v.PR.HeadRefOid}, now)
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
