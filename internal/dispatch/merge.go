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
			d.updateConflicts(ctx, r, v)
			return true
		}
		d.logf("%s %s: update branch: %v", r.Name, b.ID, err)
		return false
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.PRUpdated, Detail: detail, Link: v.PR.URL})
	return true
}

// doRestart carries out a.Method on GitHub, returning the new head sha when
// the call itself produced one (empty commit; update returns "").
func doRestart(ctx context.Context, r *Repo, v pipeline.View, a pipeline.RestartChecks) (string, error) {
	switch a.Method {
	case pipeline.RestartEmptyCommit:
		return r.GH.EmptyCommit(ctx, v.PR.HeadRefName, a.Head, pipeline.RestartCommitMessage)
	case pipeline.RestartUpdate:
		return "", r.GH.UpdateBranch(ctx, v.PR.Number)
	default:
		return "", fmt.Errorf("unknown CI restart method %q", a.Method)
	}
}

// restartChecks restarts CI on a merge-line PR whose checks stopped
// reporting, as pipeline.waitChecks decided: it updates the branch from the
// base or adds an empty commit on top of Head, then records the restart at the
// head the PR has after it, so the restart counts there. A restart GitHub
// refused counts too, at the old head, so the next deadline asks the lead
// instead of trying again; no answer from GitHub records nothing, and an
// update conflict sends the bead to its author.
func (d *Dispatcher) restartChecks(ctx context.Context, r *Repo, v pipeline.View, a pipeline.RestartChecks) {
	b := v.Bead
	what := "update branch"
	failHandoff := "updating the branch from " + r.Cfg.Repo.DefaultBranch
	if a.Method == pipeline.RestartEmptyCommit {
		what = "empty commit"
		failHandoff = "adding an empty commit"
	}
	head, err := doRestart(ctx, r, v, a)
	switch {
	case err != nil && github.Transient(err):
		d.logf("%s %s: %s to restart CI: no answer from GitHub, trying again next tick: %v", r.Name, b.ID, what, err)
		return
	case err != nil && a.Method == pipeline.RestartUpdate && isConflict(err):
		d.updateConflicts(ctx, r, v)
		return
	case err != nil:
		d.logf("%s %s: %s to restart CI: %v", r.Name, b.ID, what, err)
		d.recordRestart(ctx, r, v, a.Head, "no check running at "+a.Head+"; "+failHandoff+" to start CI failed: "+oneLine(err.Error(), 300))
		return
	}
	d.restarted(ctx, r, v, a, head)
}

// restarted logs and records a CI restart at the head the PR has after it
// (newHead when the restart returned it, else read back from GitHub, falling
// back to the head before): pipeline.RestartCI reads the record so the
// restart is not tried again at that head.
func (d *Dispatcher) restarted(ctx context.Context, r *Repo, v pipeline.View, a pipeline.RestartChecks, newHead string) {
	from, head := a.Head, newHead
	if head == "" {
		head = from
		if pr, err := r.GH.PR(ctx, strconv.Itoa(v.PR.Number)); err == nil && pr.HeadRefOid != "" {
			head = pr.HeadRefOid
		}
	}
	detail := "update at " + from
	handoff := "no check running at " + from + "; merged " + r.Cfg.Repo.DefaultBranch + " into the branch to start CI"
	if a.Method == pipeline.RestartEmptyCommit {
		detail = "empty commit at " + from
		handoff = "no check running at " + from + "; added an empty commit to start CI"
	}
	b := v.Bead
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.CIRestart, Detail: detail, Link: v.PR.URL})
	d.recordRestart(ctx, r, v, head, handoff)
}

// recordRestart records on the bead a CI restart that left the PR at head.
func (d *Dispatcher) recordRestart(ctx context.Context, r *Repo, v pipeline.View, head, handoff string) {
	b := v.Bead
	w := d.ownRecord(runrec.ModeStalled, b.Stage())
	w.PR, w.Head, w.Handoff = v.PR.URL, head, handoff
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: beads.StatusOpen}
	if err := d.commit(ctx, r, b.ID, actorDispatcher, v.State, &w, u); err != nil {
		d.logf("%s %s: CI restart record: %v", r.Name, b.ID, err)
	}
}

// updateConflicts sends the bead to its author: GitHub could not merge the
// base into the branch.
func (d *Dispatcher) updateConflicts(ctx context.Context, r *Repo, v pipeline.View) {
	base := r.Cfg.Repo.DefaultBranch
	d.act(ctx, r, v, pipeline.Move{From: v.Bead.Stage(), To: beads.StageChanges, Mode: runrec.ModeUpdate,
		Handoff: pipeline.UpdateHandoff(base), Event: events.PRConflict, Detail: "conflicts with " + base + " → changes"})
}

// mergedPRs are the factory's merge records in r, for pipeline.Trace; none
// when the event log cannot be read, so no bug counts as an escape.
func (d *Dispatcher) mergedPRs(r *Repo) []pipeline.Merged {
	evs, err := events.Read(events.Path(r.Path))
	if err != nil {
		d.logf("%s: merge records: %v", r.Name, err)
	}
	return pipeline.MergedPRs(evs)
}

func isConflict(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "conflict")
}

// merge asks GitHub to merge the PR with m, as pipeline.NextMerge decided,
// and records on the bead a merge that left the PR open, for NextMerge to
// decide the next one from; pending is the event logged when GitHub accepts
// it without merging. A transient failure is no answer from GitHub, so it is
// not recorded. A refusal reads the branch rules again, so a refused method
// is replaced.
func (d *Dispatcher) merge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge, pending string) {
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
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: pending, Detail: m.Head, Link: v.PR.URL})
}

// recordMerge records on the bead a merge of m that left the PR open, with
// GitHub's refusal ("" when it accepted the merge).
func (d *Dispatcher) recordMerge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge, refused string) {
	handoff := "GitHub accepted the merge at " + m.Head + "; the PR is not merged yet"
	if refused != "" {
		handoff = "GitHub refused the merge at " + m.Head + ": " + refused
	}
	w := d.ownRecord(runrec.ModeMergeTry, v.Bead.Stage())
	w.PR, w.Head, w.Handoff = v.PR.URL, m.Head, handoff
	w.MergeTry = &runrec.MergeTry{Method: m.Method, Refused: refused}
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: beads.StatusOpen}
	if err := d.commit(ctx, r, v.Bead.ID, actorDispatcher, v.State, &w, u); err != nil {
		d.logf("%s %s: merge record: %v", r.Name, v.Bead.ID, err)
	}
}

// enqueue hands a PR to GitHub's merge queue: a merge that GitHub accepts
// and the queue lands later.
func (d *Dispatcher) enqueue(ctx context.Context, r *Repo, v pipeline.View, q pipeline.Enqueue) {
	method := "merge"
	if p := d.policy(r); len(p.MergeMethods) > 0 {
		method = p.MergeMethods[0]
	}
	d.merge(ctx, r, v, pipeline.Merge{Method: method, Head: q.Head}, events.MergeQueued)
}

// dropRequestedNow reads bead id again and says whether it must be left
// alone: it has a drop request, or cannot be read. factory drop writes its
// request from another process, maybe after this tick listed the bead, so
// merge and enqueue ask just before GitHub, and startRun before it claims;
// the next tick carries out the drop.
func (d *Dispatcher) dropRequestedNow(ctx context.Context, r *Repo, id string) bool {
	b, err := r.BD.Show(ctx, id)
	return err != nil || b.Has(beads.DropRequested)
}

// postMerge closes out a merged bead: files the beads its state holds to
// file and the merge review's follow-ups, removes the workspace and branch,
// closes the bead; the tick closes its epic (closeDoneEpics). Each step can
// run twice; the bead is closed last so a tick that dies halfway is finished
// by the next one.
func (d *Dispatcher) postMerge(ctx context.Context, r *Repo, v pipeline.View) {
	b, pr := v.Bead, v.PR
	sha := ""
	if pr.MergeCommit != nil {
		sha = pr.MergeCommit.Oid
	}
	ev := events.Event{Bead: b.ID, Title: b.Title, Event: events.PRMerged, Detail: sha, Link: pr.URL}
	var followups []pipeline.ToFile
	if len(v.State.Followups) > 0 {
		followups = pipeline.MergeFollowups(v.State, b.ID, pr.URL, d.mergedPRs(r))
	}
	n := notify.Notice{Kind: notify.Merged, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: pr.URL}
	if k := len(followups); k == 1 {
		n.Line = "1 follow-up filed."
	} else if k > 1 {
		n.Line = fmt.Sprintf("%d follow-ups filed.", k)
	}
	d.noticeOnce(ctx, r, ev, n)

	var filed bool
	if v.State, filed = d.fileFound(ctx, r, v); !filed {
		return // the bead stays open, so a later tick files them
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
			if existing[f.Spec.Title] {
				continue
			}
			id, err := r.BD.File(ctx, actorDispatcher, f.Spec)
			if err != nil {
				d.logf("%s %s: follow-up %q: %v", r.Name, b.ID, f.Spec.Title, err)
				return
			}
			_ = r.Log.Add(events.Event{Bead: id, Title: f.Spec.Title, Event: events.BeadFiled, Detail: "follow-up of " + b.ID})
			if f.Escape != nil {
				_ = r.Log.Add(pipeline.EscapeEvent(id, f.Spec.Title, *f.Escape))
			}
		}
	}

	if err := d.removeBead(ctx, r, b.ID, pr.HeadRefName); err != nil {
		d.logf("%s %s: cleanup: %v", r.Name, b.ID, err)
	}
	if err := r.BD.Close(ctx, b.ID, actorDispatcher, pipeline.MergedReason(pr.URL, sha)); err != nil {
		d.logf("%s %s: close: %v", r.Name, b.ID, err)
		return
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadClosed, Detail: "merged", Link: pr.URL})
}
