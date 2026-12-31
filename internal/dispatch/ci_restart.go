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

// noChecks restarts CI on a PR head whose checks stalled, or tells the lead.
// When pipeline.RestartCI says so, it updates the branch from the base or
// adds an empty commit (the new head starts CI) and records the restart; an
// update conflict sends the bead to its author. A restart that failed records
// nothing, so the next tick tries it again. Otherwise the lead hears of it
// once per head: the bead keeps waiting, and a push starts CI again.
func (d *Dispatcher) noChecks(ctx context.Context, r *Repo, v pipeline.View) {
	b, head := v.Bead, v.PR.HeadRefOid
	if pipeline.RestartCI(v) {
		a := pipeline.RestartFor(v)
		newHead, err := doRestart(ctx, r, v, a)
		switch {
		case err == nil:
			d.restarted(ctx, r, v, a, newHead)
			return
		case a.Method == pipeline.RestartUpdate && isConflict(err):
			d.updateConflicts(ctx, r, v)
			return
		}
		d.logf("%s %s: %s to restart CI, trying again next tick: %v", r.Name, b.ID, a.Method, err)
	}
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.CINone, Detail: "no checks at " + head, Link: v.PR.URL},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: v.PR.URL,
			Line: pipeline.NoChecksLine(v.CI),
			Body: []string{"GitHub may have dropped the event that starts CI. Push to the branch to start it again; closing the PR drops the bead."}})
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
	failHandoff := "updating the branch from " + r.Branch()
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
		d.recordRestart(ctx, r, v, a.Head, "no check running at "+a.Head+"; "+failHandoff+" to start CI failed: "+pipeline.OneLine(err.Error(), 300))
		return
	}
	d.restarted(ctx, r, v, a, head)
}

// restarted logs and records a CI restart at the head the PR has after it
// (newHead when the restart returned it, else read back from GitHub, falling
// back to the head before): pipeline.RestartCI reads the record so the
// restart is not tried again at that head.
func (d *Dispatcher) restarted(ctx context.Context, r *Repo, v pipeline.View, a pipeline.RestartChecks, newHead string) {
	b := v.Bead
	from, head := a.Head, newHead
	if head == "" {
		head = from
		pr, err := r.GH.PR(ctx, strconv.Itoa(v.PR.Number))
		switch {
		case err != nil:
			d.logf("%s %s: could not read the PR after %s to restart CI; using old head %s: %v", r.Name, b.ID, a.Method, from, err)
		case pr.HeadRefOid != "":
			head = pr.HeadRefOid
		}
	}
	detail := "update at " + from
	handoff := "no check running at " + from + "; merged " + r.Branch() + " into the branch to start CI"
	if a.Method == pipeline.RestartEmptyCommit {
		detail = "empty commit at " + from
		handoff = "no check running at " + from + "; added an empty commit to start CI"
	}
	d.recordBeadEvent(r, events.Event{Bead: b.ID, Title: b.Title, Event: events.CIRestart, Detail: detail, Link: v.PR.URL})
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

// rerun records the rerun on the bead, then reruns the failed jobs of each
// workflow run behind the failed checks. The record counts reruns per head
// (pipeline.TriageCI), so it comes first: a rerun GitHub refuses still
// counts, and a run refused every time ends with the lead asked. Without the
// record nothing is rerun; the next tick decides again.
func (d *Dispatcher) rerun(ctx context.Context, r *Repo, v pipeline.View, a pipeline.Rerun) {
	b := v.Bead
	names := make([]string, 0, len(a.Checks))
	for _, c := range a.Checks {
		names = append(names, c.Label())
	}
	why := "the jobs stopped before the checks could finish"
	if a.Kind == pipeline.RerunFlaky {
		why = "the author judged the failure flaky and unrelated to the change"
	}
	w := d.ownRecord(runrec.ModeRerun, b.Stage())
	w.PR, w.Head = v.PR.URL, a.Head
	w.Handoff, w.Rerun = "reran "+strings.Join(names, ", ")+": "+why, pipeline.RerunFacts(a)
	u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: beads.StatusOpen}
	if err := d.commit(ctx, r, b.ID, actorDispatcher, v.State, &w, u); err != nil {
		d.logf("%s %s: rerun record, nothing rerun: %v", r.Name, b.ID, err)
		return
	}
	done := map[int64]bool{}
	for _, c := range a.Checks {
		id := c.RunID()
		if id == 0 || done[id] {
			continue
		}
		done[id] = true
		if err := r.GH.RerunFailed(ctx, id); err != nil {
			d.logf("%s %s: rerun %d: %v", r.Name, b.ID, id, err)
		}
	}
	d.recordBeadEvent(r, events.Event{Bead: b.ID, Title: b.Title, Event: events.CIRerun, Detail: a.Kind + ": " + strings.Join(names, ", "), Link: v.PR.URL})
}
