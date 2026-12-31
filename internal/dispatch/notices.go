package dispatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

func (d *Dispatcher) send(ctx context.Context, m notify.Message) {
	if err := d.Notifier.Send(ctx, m); err != nil {
		d.logf("notify: %v", err)
	}
}

// noticeOnce logs ev once and sends n only the first time.
func (d *Dispatcher) noticeOnce(ctx context.Context, r *Repo, ev events.Event, n notify.Notice) bool {
	added, err := r.Log.Once(ev)
	if err != nil {
		d.logf("%s %s: record %s: %v", r.Name, ev.Bead, ev.Event, err)
		return false
	}
	if added {
		d.send(ctx, n.Message())
	}
	return true
}

// unreadable tells the lead, once, that a bead's stored state cannot be
// read: the dispatcher leaves the bead alone until it is fixed.
func (d *Dispatcher) unreadable(ctx context.Context, r *Repo, b *beads.Bead, err error) {
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.StateUnreadable, Detail: pipeline.OneLine(err.Error(), 160)},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title,
			Line: "Its saved progress cannot be read, so the factory leaves it alone.",
			Body: []string{fmt.Sprintf("To start it over: bd update %s --unset-metadata %s", b.ID, beads.MetaKey)}})
}

func stateRecoveryHint(id string) string {
	return fmt.Sprintf("To start it over: bd update %s --unset-metadata %s, or drop it: factory drop %s", id, beads.MetaKey, id)
}

// mergeHeld tells the lead, once per distinct error, that a stage:merge bead
// could not be observed and so holds the repo's merge line
// (pipeline.MergeLine). It stands in for unreadable on such a bead, so the
// lead gets one notice, with the way to start the bead over when its state
// is what cannot be read.
func (d *Dispatcher) mergeHeld(ctx context.Context, r *Repo, b *beads.Bead, err error) {
	detail := pipeline.OneLine(err.Error(), 160)
	fix := "Fix the cause, or drop it: factory drop " + b.ID
	if errors.Is(err, pipeline.ErrStateUnreadable) {
		fix = stateRecoveryHint(b.ID)
	}
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.MergeHeld, Detail: detail},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title,
			Line: fmt.Sprintf("It cannot be observed, so no PR in %s merges until it is fixed: %s", r.Name, detail),
			Body: []string{fix}})
}

// escalated logs an escalation and asks the lead the way an engineer asks
// a lead: the recommended path, with OK, Stop and Tell me more. Nothing
// moves on silence; the bead waits for the answer. Without a question q, Stop
// is bound to the bead's latest question in b's state, which an escalation
// without one leaves as it is.
func (d *Dispatcher) escalated(ctx context.Context, r *Repo, b *beads.Bead, kind notify.Kind, q *contract.Question, pr string) {
	s, _ := r.state(ctx, b)
	n := notify.Notice{Kind: kind, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: pr,
		Line:    "It needs you, but no question was recorded. Reply with what to do.",
		Options: []notify.Option{{Label: "Stop", Data: answerData(r.Name, b.ID, s.QuestionID(), "stop")}}}
	if q != nil {
		n.Line = q.Line()
		n.Options = []notify.Option{
			{Label: "OK", Data: answerData(r.Name, b.ID, q.ID, "ok")},
			{Label: "Stop", Data: answerData(r.Name, b.ID, q.ID, "stop")},
			{Label: "Tell me more", Data: answerData(r.Name, b.ID, q.ID, "more")},
		}
	}
	d.recordBeadEvent(r, events.Event{Bead: b.ID, Title: b.Title, Event: events.Escalated, Detail: pipeline.OneLine(n.Line, 160), Link: pr})
	d.send(ctx, n.Message())
}

// waitingApproval tells the lead, once per PR head, that checks at the head
// wait for their approval of an environment deployment
// (pipeline.WaitingApproval). The bead keeps waiting.
func (d *Dispatcher) waitingApproval(ctx context.Context, r *Repo, v pipeline.View) {
	checks := pipeline.WaitingApproval(v)
	if len(checks) == 0 {
		return
	}
	b, head := v.Bead, v.PR.HeadRefOid
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.CIWaiting, Detail: "waiting for approval at " + head, Link: v.PR.URL},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title, Link: v.PR.URL,
			Line: pipeline.WaitingApprovalLine(checks),
			Body: []string{"Approve it on the PR's workflow run (Review deployments) to let CI run; the bead waits until then."}})
}
