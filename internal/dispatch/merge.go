package dispatch

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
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
// head, as pipeline.NextMerge decided. A merge that leaves the PR open is
// recorded on the bead, which is what NextMerge decides the next one from:
// GitHub's refusal (the branch rules are then read again, so a refused
// method is replaced), or GitHub accepting the merge without merging the PR
// (a merge queue, say). A network or 5xx failure is no answer from GitHub:
// nothing is recorded and the next tick asks again.
func (d *Dispatcher) merge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge) {
	b := v.Bead
	if d.dropRequestedNow(ctx, r, b.ID) {
		return
	}
	err := r.GH.Merge(ctx, v.PR.Number, m.Method, m.Head)
	switch {
	case err != nil && github.Transient(err):
		d.logf("%s %s: merge: no answer from GitHub, trying again next tick: %v", r.Name, b.ID, err)
		return
	case err != nil:
		d.logf("%s %s: GitHub refused the merge (%s); reading the branch rules again: %v", r.Name, b.ID, m.Method, err)
		d.recordMerge(ctx, r, v, m, oneLine(err.Error(), 300))
		_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.MergeRefused, Detail: m.Head, Link: v.PR.URL})
		d.loadRules(ctx, r)
		return
	}
	if pr, err := r.GH.PR(ctx, strconv.Itoa(v.PR.Number)); err == nil && pr.State == github.PRMerged {
		v.PR = pr
		d.postMerge(ctx, r, v)
		return
	}
	// Accepted but not seen merged: closing out now would delete the head
	// branch, which closes the PR. A later tick sees the merge and closes the
	// bead out then.
	d.logf("%s %s: GitHub accepted the merge but the PR is not merged yet; waiting for it", r.Name, b.ID)
	d.recordMerge(ctx, r, v, m, "")
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.MergePending, Detail: m.Head, Link: v.PR.URL})
}

// recordMerge records on the bead a merge of m that left the PR open, with
// GitHub's refusal ("" when it accepted the merge).
func (d *Dispatcher) recordMerge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge, refused string) {
	now := d.Now()
	handoff := "GitHub accepted the merge at " + m.Head + "; the PR is not merged yet"
	if refused != "" {
		handoff = "GitHub refused the merge at " + m.Head + ": " + refused
	}
	w := runrec.Write{Run: newID(runPrefix+"dispatch-", now), Mode: runrec.ModeMergeTry, Outcome: v.Bead.Stage(),
		PR: v.PR.URL, Head: m.Head, Started: now, Ended: now, Handoff: handoff,
		MergeTry: &runrec.MergeTry{Method: m.Method, Refused: refused}}
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: "open"}
	if err := d.commit(ctx, r, v.Bead.ID, actorDispatcher, v.State, w, u); err != nil {
		d.logf("%s %s: merge record: %v", r.Name, v.Bead.ID, err)
	}
}

// enqueue hands the head of the line to GitHub's merge queue, and records
// it on the bead: MergeLine hands each head to the queue once.
func (d *Dispatcher) enqueue(ctx context.Context, r *Repo, v pipeline.View, q pipeline.Enqueue) {
	b := v.Bead
	if d.dropRequestedNow(ctx, r, b.ID) {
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
	d.recordMerge(ctx, r, v, pipeline.Merge{Method: method, Head: q.Head}, "")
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
			return // cannot check for duplicates; try again next tick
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
