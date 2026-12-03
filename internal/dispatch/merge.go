package dispatch

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// updateBranch brings a PR up to date with the base branch on GitHub (base
// merged into the PR branch, no force push) and logs why (detail). A clean
// update of the reviewed head keeps the approval, so only CI runs again. If
// GitHub cannot merge the base in, the author resolves it. It reports
// whether the bead was handled: updated, or sent to its author.
func (d *Dispatcher) updateBranch(ctx context.Context, r *Repo, v pipeline.View, detail string) bool {
	b := v.Bead
	if err := r.GH.UpdateBranch(ctx, v.PR.Number); err != nil {
		if isConflict(err) {
			base := r.Cfg.Repo.DefaultBranch
			d.act(ctx, r, v, pipeline.Move{From: b.Stage(), To: beads.StageChanges, Mode: runrec.ModeUpdate,
				Handoff: pipeline.UpdateHandoff(base), Event: events.PRConflict, Detail: "conflicts with " + base + " → changes"})
			return true
		}
		d.logf("%s %s: update branch: %v", r.Name, b.ID, err)
		return false
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.PRUpdated, Detail: detail, Link: v.PR.URL})
	return true
}

func isConflict(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "conflict")
}

// merge merges the head of the line at the reviewed (or cleanly updated)
// head. A refusal is retried once, whatever GitHub's wording: the first
// refusal at a head is logged and the branch rules are read again (a
// refused method is then replaced); the second refusal at the same head
// goes to the lead. A changed head is a new attempt. A merge GitHub already
// accepted at this head is not asked for again: the PR is waiting to merge.
func (d *Dispatcher) merge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge) {
	b := v.Bead
	if r.Log.Seen(b.ID, events.MergePending, m.Head) || d.dropRequestedNow(ctx, r, b.ID) {
		return
	}
	err := r.GH.Merge(ctx, v.PR.Number, m.Method, m.Head)
	if err != nil {
		ev := events.Event{Bead: b.ID, Title: b.Title, Event: events.MergeRefused, Detail: m.Head, Link: v.PR.URL}
		if !r.Log.Seen(b.ID, ev.Event, ev.Detail) {
			d.logf("%s %s: GitHub refused the merge (%s); reading the branch rules again and retrying once: %v", r.Name, b.ID, m.Method, err)
			_ = r.Log.Add(ev)
			d.loadRules(ctx, r)
			return
		}
		d.act(ctx, r, v, pipeline.Escalate{Mode: runrec.ModeMerge, Handoff: "merge refused twice: " + oneLine(err.Error(), 300),
			Question: &contract.Question{
				Proposal: "I'll try the merge again once you have cleared what GitHub refused, or close the bead if you merge it yourself.",
				Ask:      "GitHub refused to merge the PR twice: " + oneLine(err.Error(), 200),
				Options: []contract.Option{
					{Choice: "Fix the cause, then OK", Consequence: "the bead goes back to the merge line."},
					{Choice: "Merge the PR by hand, then OK", Consequence: "the bead is closed as merged."},
				},
				Pick: "A", Why: "the change was reviewed and is green."}})
		return
	}
	pr, err := r.GH.PR(ctx, strconv.Itoa(v.PR.Number))
	if err != nil {
		return // the next tick sees it merged
	}
	if pr.State != github.PRMerged {
		// Accepted but not merged (a merge queue, say): closing out now would
		// delete the head branch, which closes the PR. A later tick sees the
		// merge and closes the bead out then.
		ev := events.Event{Bead: b.ID, Title: b.Title, Event: events.MergePending, Detail: m.Head, Link: pr.URL}
		if ok, _ := r.Log.Once(ev); ok {
			d.logf("%s %s: GitHub accepted the merge but the PR is %s; waiting for it to merge", r.Name, b.ID, pr.State)
		}
		return
	}
	v.PR = pr
	d.postMerge(ctx, r, v)
}

// enqueue hands the head of the line to GitHub's merge queue, once per head.
func (d *Dispatcher) enqueue(ctx context.Context, r *Repo, v pipeline.View, q pipeline.Enqueue) {
	b := v.Bead
	if r.Log.Seen(b.ID, events.MergeQueued, q.Head) || d.dropRequestedNow(ctx, r, b.ID) {
		return
	}
	method := "merge"
	if p := d.policy(r); len(p.MergeMethods) > 0 {
		method = p.MergeMethods[0]
	}
	if err := r.GH.Merge(ctx, v.PR.Number, method, q.Head); err != nil {
		d.logf("%s %s: merge queue: %v", r.Name, b.ID, err)
		return
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.MergeQueued, Detail: q.Head, Link: v.PR.URL})
}

// dropRequestedNow reads bead id again and says whether it must not be
// merged: it has a drop request, or cannot be read. factory drop writes its
// request from another process, maybe after this tick listed the bead, so
// merge and enqueue ask just before GitHub; the next tick carries out the
// drop.
func (d *Dispatcher) dropRequestedNow(ctx context.Context, r *Repo, id string) bool {
	b, err := r.BD.Show(ctx, id)
	return err != nil || b.Has(beads.DropRequested)
}

// postMerge closes out a merged bead: files the merge review's follow-ups,
// removes the worktree and branch, closes the bead, then its epic if
// this was the last open child. Each step can run twice; the bead is closed
// last so a tick that dies halfway is finished by the next one.
func (d *Dispatcher) postMerge(ctx context.Context, r *Repo, v pipeline.View) {
	b, pr := v.Bead, v.PR
	sha := ""
	if pr.MergeCommit != nil {
		sha = pr.MergeCommit.Oid
	}
	ev := events.Event{Bead: b.ID, Title: b.Title, Link: pr.URL}
	ev.Event, ev.Detail = events.PRMerged, sha
	followups := pipeline.MergeFollowups(v.State, b.ID, pr.URL)
	if ok, _ := r.Log.Once(ev); ok {
		n := notify.Notice{Kind: notify.Merged, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: pr.URL}
		if k := len(followups); k == 1 {
			n.Line = "1 follow-up filed."
		} else if k > 1 {
			n.Line = fmt.Sprintf("%d follow-ups filed.", k)
		}
		d.send(ctx, n.Message())
	}

	if len(followups) > 0 {
		existing := map[string]bool{}
		if all, err := r.BD.List(ctx, "open,in_progress,blocked,deferred,closed", ""); err == nil {
			for _, x := range all {
				existing[x.Title] = true
			}
		} else {
			// Cannot check for duplicates; try again next tick.
			d.logf("%s %s: follow-ups: list beads: %v", r.Name, b.ID, err)
			return
		}
		for _, f := range followups {
			if existing[f.Title] {
				continue
			}
			id, err := r.BD.File(ctx, actorDispatcher, f)
			if err != nil {
				d.logf("%s %s: follow-up %q: %v", r.Name, b.ID, f.Title, err)
				return
			}
			_ = r.Log.Add(events.Event{Bead: id, Title: f.Title, Event: events.BeadFiled, Detail: "follow-up of " + b.ID})
		}
	}

	if err := r.Git.RemoveBead(ctx, b.ID, pr.HeadRefName); err != nil {
		d.logf("%s %s: cleanup: %v", r.Name, b.ID, err)
	}
	if err := r.BD.Close(ctx, b.ID, actorDispatcher, pipeline.MergedReason(pr.URL, sha)); err != nil {
		d.logf("%s %s: close: %v", r.Name, b.ID, err)
		return
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadClosed, Detail: "merged", Link: pr.URL})

	if b.Parent == "" {
		if full, err := r.BD.Show(ctx, b.ID); err == nil {
			b.Parent = full.Parent
		}
	}
	if b.Parent != "" {
		kids, err := r.BD.Children(ctx, b.Parent)
		if err != nil {
			return
		}
		for _, k := range kids {
			if k.Status != "closed" {
				return
			}
		}
		if err := r.BD.Close(ctx, b.Parent, actorDispatcher, "Every child merged; last was "+b.ID); err == nil {
			_ = r.Log.Add(events.Event{Bead: b.Parent, Event: events.BeadClosed, Detail: "epic complete"})
		}
	}
}
