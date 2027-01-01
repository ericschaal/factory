package dispatch

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

// pendingNotices holds, oldest first, the messages whose send failed for a
// reason that may pass (notify.RetryableError), or that arrived while another
// waited or was being sent, until a tick delivers them or gives them up. They
// live in memory only: a restart loses them.
type pendingNotices struct {
	mu    sync.Mutex
	queue []pendingNotice
	// sending reserves the one send going at a time, a new message's or a
	// tick's: its message is off the queue, and what arrives meanwhile
	// waits, so the send's failure holds off everything behind it.
	sending bool
	retryAt time.Time // holds sending off after a failed one (pipeline.NoticeHeldOff)
}

type pendingNotice struct {
	m      notify.Message
	queued time.Time
}

func (p *pendingNotices) queuedTimes() []time.Time {
	at := make([]time.Time, len(p.queue))
	for i, n := range p.queue {
		at[i] = n.queued
	}
	return at
}

// remove takes the messages at indexes off the queue and returns them; the
// others keep their order.
func (p *pendingNotices) remove(indexes []int) []pendingNotice {
	if len(indexes) == 0 {
		return nil
	}
	var removed, kept []pendingNotice
	for i, n := range p.queue {
		if slices.Contains(indexes, i) {
			removed = append(removed, n)
		} else {
			kept = append(kept, n)
		}
	}
	p.queue = kept
	return removed
}

// heldOff reports whether a failed send still holds sending off at now
// (pipeline.NoticeHeldOff), and forgets the retry time once it does not, so
// a time the clock was set back from cannot hold sending off again later.
func (p *pendingNotices) heldOff(now time.Time) bool {
	if !pipeline.NoticeHeldOff(p.retryAt, now) {
		p.retryAt = time.Time{}
		return false
	}
	return true
}

// failed puts m, whose reserved send failed for a reason that may pass,
// back at the head of the queue and holds sending off as retry asks.
func (p *pendingNotices) failed(m pendingNotice, retry *notify.RetryableError, now time.Time) {
	p.retryAt = pipeline.NoticeRetryAt(now, retry.After)
	p.queue = append([]pendingNotice{m}, p.queue...)
}

// send delivers m to the lead, at once or on a later tick
// (pipeline.NoticeAdmission); a send that fails for a reason that may pass
// makes m wait for one too.
func (d *Dispatcher) send(ctx context.Context, m notify.Message) {
	p := &d.pending
	// The clock is read under the lock, here and in retryNotices: a reading
	// from before another send set the retry time would make that time look
	// too far ahead to be real.
	p.mu.Lock()
	now := d.Now()
	p.heldOff(now)
	indexes, admit := pipeline.NoticeAdmission(p.queuedTimes(), p.sending, p.retryAt, now)
	expired := p.remove(indexes)
	switch admit {
	case pipeline.NoticeSend:
		p.sending = true
	case pipeline.NoticeHold:
		p.queue = append(p.queue, pendingNotice{m: m, queued: now})
	}
	p.mu.Unlock()
	d.logNoticesExpired(expired, now)
	switch admit {
	case pipeline.NoticeHold:
		return
	case pipeline.NoticeDrop:
		d.logf("notify: dropped, %d messages already wait for another try: %s", pipeline.NoticeRetryCapacity, pipeline.OneLine(m.Text, 160))
		return
	}

	err := d.Notifier.Send(ctx, m)
	var retry *notify.RetryableError
	p.mu.Lock()
	p.sending = false
	if errors.As(err, &retry) {
		p.failed(pendingNotice{m: m, queued: now}, retry, d.Now())
	}
	waiting := len(p.queue)
	p.mu.Unlock()
	switch {
	case retry != nil:
		d.logf("notify: will try again: %v", err)
	case err != nil:
		d.logf("notify: %v", err)
	}
	if retry == nil && waiting > 0 {
		d.wake() // what arrived during the send need not wait out the interval
	}
}

func (d *Dispatcher) logNoticesExpired(expired []pendingNotice, now time.Time) {
	for _, e := range expired {
		d.logf("notify: gave up after %s: %s", pipeline.NoticeAge(e.queued, now).Round(time.Second), pipeline.OneLine(e.m.Text, 160))
	}
}

// retryNotices sends the waiting messages, oldest first, until one fails, the
// queue is empty, another send is going or the tick's share is used. The
// lock is never held across a send.
func (d *Dispatcher) retryNotices(ctx context.Context) {
	p := &d.pending
	for range pipeline.NoticeRetryPerTick {
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		now := d.Now()
		expired := p.remove(pipeline.NoticesExpired(p.queuedTimes(), now))
		due := !p.heldOff(now) && !p.sending && len(p.queue) > 0
		var head pendingNotice
		if due {
			head, p.queue = p.queue[0], p.queue[1:]
			p.sending = true
		}
		p.mu.Unlock()
		d.logNoticesExpired(expired, now)
		if !due {
			return
		}

		err := d.Notifier.Send(ctx, head.m)
		var retry *notify.RetryableError
		p.mu.Lock()
		p.sending = false
		if errors.As(err, &retry) {
			p.failed(head, retry, d.Now())
			waiting := len(p.queue)
			p.mu.Unlock()
			d.logf("notify: will try again, %d waiting: %v", waiting, err)
			return
		}
		p.mu.Unlock()
		if err != nil {
			d.logf("notify: %v", err)
		}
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
			Body: []string{pipeline.StateRecoveryHint(b)}})
}

// dropHeld tells the lead, once per distinct error, that b's drop waits
// because its PR merged first and the state its close-out needs cannot be
// read. The detail's prefix keeps an earlier unreadable notice for the same
// error from suppressing this one.
func (d *Dispatcher) dropHeld(ctx context.Context, r *Repo, b *beads.Bead, err error) {
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.StateUnreadable, Detail: "drop held: " + pipeline.OneLine(err.Error(), 160)},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title,
			Line: "Your drop is on hold: its PR merged first, and its saved progress cannot be read.",
			Body: []string{pipeline.StateRecoveryHint(b)}})
}

// mergeHeld tells the lead, once per distinct error, that a stage:merge bead
// could not be observed and so holds the repo's merge line
// (pipeline.MergeLine). It stands in for unreadable on such a bead, so the
// lead gets one notice, with the way to recover the bead when its state is
// what cannot be read.
func (d *Dispatcher) mergeHeld(ctx context.Context, r *Repo, b *beads.Bead, err error) {
	detail, line, fix := pipeline.MergeHeldText(r.Name, b, err)
	d.noticeOnce(ctx, r,
		events.Event{Bead: b.ID, Title: b.Title, Event: events.MergeHeld, Detail: detail},
		notify.Notice{Kind: notify.Failed, Repo: r.Name, Bead: b.ID, Title: b.Title,
			Line: line,
			Body: []string{fix}})
}

// escalated logs an escalation and asks the lead the way an engineer asks
// a lead: the recommended path, with OK, Stop and Tell me more. Nothing
// moves on silence; the bead waits for the answer. Without a question q, Stop
// is bound to the bead's latest question in b's state, which an escalation
// without one leaves as it is.
func (d *Dispatcher) escalated(ctx context.Context, r *Repo, b *beads.Bead, kind notify.Kind, q *contract.Question, pr string) {
	s, _, _ := pipeline.LoadState(b)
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

// noticeNewBeads logs bead.filed once per bead in listed created since the
// log began.
func (d *Dispatcher) noticeNewBeads(r *Repo, listed []beads.Bead) {
	for _, b := range listed {
		if b.CreatedAt.After(r.Log.First) && !b.Has(beads.DropRequested) && !r.Log.SeenEvent(b.ID, events.BeadFiled) {
			d.recordBeadEvent(r, events.Event{
				Bead: b.ID, Title: b.Title, Event: events.BeadFiled,
				Detail: strings.Join(b.Labels, " "),
			})
		}
	}
}

// noticePR logs pr.opened and branch.pushed once per PR and head.
func (d *Dispatcher) noticePR(r *Repo, b *beads.Bead, pr *github.PR) {
	d.recordBeadEventOnce(r, events.Event{
		Bead: b.ID, Title: b.Title, Event: events.PROpened,
		Detail: pr.Describe(), Link: pr.URL,
	})
	if pr.State == github.PROpen {
		d.recordBeadEventOnce(r, events.Event{
			Bead: b.ID, Title: b.Title, Event: events.BranchPushed,
			Detail: pr.HeadRefOid, Link: pr.URL,
		})
	}
}
