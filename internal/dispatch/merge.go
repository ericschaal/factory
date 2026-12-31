package dispatch

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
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
	d.recordBeadEvent(r, events.Event{Bead: b.ID, Title: b.Title, Event: events.PRUpdated, Detail: detail, Link: v.PR.URL})
	return true
}

// updateConflicts sends the bead to its author: GitHub could not merge the
// base into the branch.
func (d *Dispatcher) updateConflicts(ctx context.Context, r *Repo, v pipeline.View) {
	base := r.Branch()
	d.act(ctx, r, v, pipeline.Move{From: v.Bead.Stage(), To: beads.StageChanges, Mode: runrec.ModeUpdate,
		Handoff: pipeline.UpdateHandoff(base), Event: events.PRConflict, Detail: "conflicts with " + base + " → changes"})
}

// mergedPRs are the factory's merge records in r, for pipeline.Trace; none
// when the event log cannot be read, so no bug counts as an escape.
func (d *Dispatcher) mergedPRs(r *Repo) []pipeline.Merged {
	evs, err := r.Log.Read()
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
// and records on the bead a merge that was not seen merged, for NextMerge to
// decide the next one from; pending is the event logged when GitHub accepts
// it without a confirmed merge. A transient failure is no answer from GitHub,
// so it is not recorded. A refusal reads the branch rules again, so a refused
// method is replaced.
func (d *Dispatcher) merge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge, pending string) {
	b := v.Bead
	lock, err := r.tryMergeDrop(b.ID)
	if err != nil {
		if !errors.Is(err, filelock.ErrLocked) {
			d.logf("%s %s: merge lock: %v", r.Name, b.ID, err)
		}
		return
	}
	defer lock.Close()
	if d.dropRequestedNow(ctx, r, b.ID) {
		return
	}
	err = r.GH.Merge(ctx, v.PR.Number, m.Method, m.Head)
	switch {
	case err != nil && github.Transient(err):
		d.logf("%s %s: merge: no answer from GitHub, trying again next tick: %v", r.Name, b.ID, err)
		return
	case err != nil:
		refused := pipeline.OneLine(err.Error(), 300)
		d.logf("%s %s: GitHub refused the merge (%s); reading the branch rules again: %v", r.Name, b.ID, m.Method, err)
		d.recordMerge(ctx, r, v, m, refused, "GitHub refused the merge at "+m.Head+": "+refused)
		d.recordBeadEvent(r, events.Event{Bead: b.ID, Title: b.Title, Event: events.MergeRefused, Detail: m.Head, Link: v.PR.URL})
		d.loadRules(ctx, r)
		return
	}
	pr, err := r.GH.PR(ctx, strconv.Itoa(v.PR.Number))
	if err == nil && pr.State == github.PRMerged {
		v.PR = pr
		d.postMerge(ctx, r, v)
		return
	}
	// Accepted but not seen merged: closing out now would delete the head
	// branch, which closes the PR. A later tick sees the merge and closes the
	// bead out then.
	handoff := "GitHub accepted the merge at " + m.Head + "; the PR is not merged yet"
	if err != nil {
		d.logf("%s %s: GitHub accepted the merge, but could not confirm whether the PR merged; waiting for it: %v", r.Name, b.ID, err)
		handoff = "GitHub accepted the merge at " + m.Head + "; could not confirm whether the PR merged: " + pipeline.OneLine(err.Error(), 300)
	} else {
		d.logf("%s %s: GitHub accepted the merge but the PR is not merged yet; waiting for it", r.Name, b.ID)
	}
	d.recordMerge(ctx, r, v, m, "", handoff)
	d.recordBeadEvent(r, events.Event{Bead: b.ID, Title: b.Title, Event: pending, Detail: m.Head, Link: v.PR.URL})
}

// recordMerge records on the bead a merge of m that was not seen merged, with
// GitHub's refusal ("" when it accepted the merge) and the handoff text.
func (d *Dispatcher) recordMerge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge, refused, handoff string) {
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

// tryMergeDrop serializes the final drop check and merge with drop requests
// from other processes in this checkout. id is the bead's canonical ID.
func (r *Repo) tryMergeDrop(id string) (*os.File, error) {
	name := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(id)))
	return filelock.TryLock(filepath.Join(runsDir(r), "merge-drop", name))
}

// dropRequestedNow reads bead id again and says whether it must be left
// alone: it has a drop request, or cannot be read. factory drop writes its
// request from another process, maybe after this tick listed the bead, so
// merge and enqueue ask just before GitHub, and startRun before it claims;
// the next tick carries out the drop.
func (d *Dispatcher) dropRequestedNow(ctx context.Context, r *Repo, id string) bool {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		d.logf("%s %s: skipping its merge or run start, cannot read the bead: %v", r.Name, id, err)
		return true
	}
	return b.Has(beads.DropRequested)
}

// postMerge closes out a merged bead: files the beads its state holds to
// file, removes the workspace and branch,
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
	if !d.noticeOnce(ctx, r, ev, notify.Notice{Kind: notify.Merged, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: pr.URL}) {
		return // Keep the bead open until the merge evidence can be saved.
	}

	var filed bool
	if v.State, filed = d.fileFound(ctx, r, v); !filed {
		return // the bead stays open, so a later tick files them
	}
	if err := d.removeBead(ctx, r, b.ID, pr.HeadRefName); err != nil {
		d.logf("%s %s: cleanup: %v", r.Name, b.ID, err)
	}
	if err := d.closeBead(ctx, r, b.ID, actorDispatcher, pipeline.MergedReason(pr.URL, sha)); err != nil {
		d.logf("%s %s: close: %v", r.Name, b.ID, err)
		return
	}
	d.recordBeadEvent(r, events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadClosed, Detail: "merged", Link: pr.URL})
}
