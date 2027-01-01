package dispatch

import (
	"context"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// act carries out one decision. Every action can be repeated safely: a tick
// that dies halfway is finished by the next one.
func (d *Dispatcher) act(ctx context.Context, r *Repo, v pipeline.View, a pipeline.Action) {
	b := v.Bead
	ev := events.Event{Bead: b.ID, Title: b.Title}
	if v.PR != nil {
		ev.Link = v.PR.URL
	}
	switch a := a.(type) {
	case pipeline.Wait:
	case pipeline.Move:
		u, outcome, err := actionUpdate(b, v.State, a)
		if err != nil {
			d.logf("%s %s: move %s → %s: %v", r.Name, b.ID, a.From, a.To, err)
			return
		}
		u.IfAssignee, u.IfStatus = beads.Ptr(""), beads.StatusOpen
		if a.Handoff != "" {
			w := d.dispatcherRecord(v, a.Mode, outcome, a.Handoff, nil)
			err = d.commit(ctx, r, b.ID, actorDispatcher, v.State, &w, u)
		} else {
			err = r.BD.Update(ctx, b.ID, actorDispatcher, u)
		}
		if err != nil {
			d.logf("%s %s: move %s → %s: %v", r.Name, b.ID, a.From, a.To, err)
			return
		}
		if a.Event != "" {
			ev.Event, ev.Detail = a.Event, a.Detail
			d.recordBeadEvent(r, ev)
		}
	case pipeline.Escalate:
		u, outcome, err := actionUpdate(b, v.State, a)
		if err != nil {
			d.logf("%s %s: escalate: %v", r.Name, b.ID, err)
			return
		}
		u.IfAssignee, u.IfStatus = beads.Ptr(""), beads.StatusOpen
		w := d.dispatcherRecord(v, a.Mode, outcome, a.Handoff, a.Question)
		if err := d.commit(ctx, r, b.ID, actorDispatcher, v.State, &w, u); err != nil {
			d.logf("%s %s: escalate: %v", r.Name, b.ID, err)
			return
		}
		d.escalated(ctx, r, b, notify.Decision, w.Question, w.PR)
	case pipeline.PostMerge:
		d.postMerge(ctx, r, v)
	case pipeline.Drop:
		dropped, dependents, err := d.dropBead(ctx, r, v, nil, a.Reason)
		if err != nil {
			d.logf("%s %s: drop: %v", r.Name, b.ID, err)
		}
		// Such a drop is no news, unless beads built on it need the lead.
		if dropped && len(dependents) > 0 {
			d.send(ctx, notify.Notice{Kind: notify.Dropped, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: ev.Link,
				Line: pipeline.OneLine(a.Reason, 160) + ".", Body: dependents}.Message())
		}
	case pipeline.UpdateBranch:
		detail := a.Reason
		if detail == "" {
			detail = "merged " + r.Branch() + " into the branch; CI reruns, review holds"
		}
		d.updateBranch(ctx, r, v, detail)
	case pipeline.RestartChecks:
		d.restartChecks(ctx, r, v, a)
	case pipeline.Merge:
		d.merge(ctx, r, v, a, events.MergePending)
	case pipeline.Enqueue:
		d.enqueue(ctx, r, v, a)
	case pipeline.Rerun:
		d.rerun(ctx, r, v, a)
	case pipeline.WithFollowups:
		s, err := d.recordFound(ctx, r, v, a)
		if err != nil {
			// Found again next tick: nothing was recorded.
			d.logf("%s %s: record beads to file: %v", r.Name, b.ID, err)
			return
		}
		v.State = s
		v.State, _ = d.fileFound(ctx, r, v)
		d.act(ctx, r, v, a.Then)
	case pipeline.ReadyToMerge:
		ev.Event, ev.Detail = events.ReadyToMerge, a.Head
		d.noticeOnce(ctx, r, ev, notify.Notice{Kind: notify.ReadyToMerge, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: v.PR.URL,
			Line: "Reviewed and green; merge when you are ready."})
	}
}

// ownRecord is the base of a record the dispatcher itself writes, stamped with
// a dispatch- run id and d.Now().
func (d *Dispatcher) ownRecord(mode, outcome string) runrec.Write {
	now := d.Now()
	return runrec.Write{Run: newID(runrec.RunPrefix+"dispatch-", now), Mode: mode, Outcome: outcome, Started: now, Ended: now}
}

// dispatcherRecord is the dispatcher's record of a move or escalation.
func (d *Dispatcher) dispatcherRecord(v pipeline.View, mode, outcome, handoff string, question *contract.Question) runrec.Write {
	w := d.ownRecord(mode, outcome)
	w.Handoff, w.Question = handoff, question
	if v.PR != nil {
		w.PR, w.Head = v.PR.URL, v.PR.HeadRefOid
	} else {
		w.PR = v.State.PR
	}
	return w
}
