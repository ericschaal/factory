package dispatch

import (
	"context"
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

var pipelineStages = []string{beads.StageImplement, beads.StageCI, beads.StageReview, beads.StageChanges, beads.StageMerge}

// tickRepo is one pass over one repo: recover, observe, decide, act, start.
func (d *Dispatcher) tickRepo(ctx context.Context, r *Repo, ctrl *config.Control) {
	inProgress, err := r.BD.List(ctx, "in_progress", "")
	if err != nil {
		d.logf("%s: bd unavailable, skipping this tick: %v", r.Name, err)
		return
	}
	d.heartbeat(ctx, r)
	d.recover(ctx, r, inProgress)
	d.noticeNewBeads(ctx, r)

	open, err := r.BD.List(ctx, "open", "")
	if err != nil {
		d.logf("%s: bd list: %v", r.Name, err)
		return
	}
	fetched := r.Git.Fetch(ctx) == nil
	if !fetched {
		d.logf("%s: git fetch failed; PR checks wait for the next tick", r.Name)
	}

	p := d.policy(r)
	var cands []pipeline.Candidate
	var merge []pipeline.View
	busy := map[string]bool{}
	for _, lr := range d.liveIn(r) {
		if a := lr.bead.Area(); a != "" {
			busy[a] = true
		}
	}
	for i := range open {
		b := &open[i]
		stage := b.Stage()
		if !inPipeline(stage) || b.Has(beads.NeedsHuman) {
			continue
		}
		if stage != beads.StageImplement && b.Area() != "" {
			busy[b.Area()] = true // its PR is in flight
		}
		needsGitHub := stage != beads.StageImplement
		if needsGitHub && !fetched {
			continue
		}
		v, err := d.observe(ctx, r, b, needsGitHub)
		if err != nil {
			d.logf("%s %s: observe: %v", r.Name, b.ID, err)
			continue
		}
		if stage == beads.StageMerge {
			merge = append(merge, v)
			continue
		}
		switch a := pipeline.Decide(v, p).(type) {
		case pipeline.Start:
			cands = append(cands, pipeline.Candidate{Bead: b, Start: a})
		default:
			d.act(ctx, r, v, a)
		}
	}
	for id, a := range pipeline.MergeLine(merge, p) {
		for _, v := range merge {
			if v.Bead.ID == id {
				d.act(ctx, r, v, a)
			}
		}
	}
	for _, v := range pipeline.Stuck(merge, p, d.Now()) {
		day := d.Now().Format("2006-01-02")
		if ok, _ := r.Log.Once(events.Event{Bead: v.Bead.ID, Title: v.Bead.Title, Event: "merge.stuck", Detail: "waiting since " + v.Approval.Since.Local().Format("Jan 2 15:04") + " (" + day + ")", Link: v.PR.URL}); ok {
			d.send(ctx, notify.Message{Text: fmt.Sprintf("%s %q\nWaiting in the merge line for over 24 hours (since %s).\n%s",
				notify.Tag(r.Name, v.Bead.ID), v.Bead.Title, v.Approval.Since.Local().Format("Jan 2 15:04"), v.PR.URL)})
		}
	}
	if fetched {
		d.closeMergedWhileWaiting(ctx, r)
	}
	d.startRuns(ctx, r, ctrl, cands, busy)
}

// closeMergedWhileWaiting closes out a bead that waits on the lead but whose
// PR was merged by hand meanwhile.
func (d *Dispatcher) closeMergedWhileWaiting(ctx context.Context, r *Repo) {
	waiting, err := r.BD.List(ctx, "blocked", beads.NeedsHuman)
	if err != nil {
		return
	}
	for i := range waiting {
		b := &waiting[i]
		if s := b.Stage(); s == "" || s == beads.StageImplement {
			continue
		}
		h, err := r.BD.History(ctx, b.ID)
		if err != nil || h.PR() == "" {
			continue
		}
		pr, err := r.GH.PR(ctx, h.PR())
		if err != nil || pr.State != "MERGED" {
			continue
		}
		d.postMerge(ctx, r, pipeline.View{Bead: b, History: h, PR: pr})
	}
}

func inPipeline(stage string) bool {
	for _, s := range pipelineStages {
		if s == stage {
			return true
		}
	}
	return false
}

// observe gathers one bead's View: its run records, and for beads past
// implement, its PR, CI on the PR head, whether it is behind, and whether the
// latest approval still holds for the current head.
func (d *Dispatcher) observe(ctx context.Context, r *Repo, b *beads.Bead, withPR bool) (pipeline.View, error) {
	h, err := r.BD.History(ctx, b.ID)
	if err != nil {
		return pipeline.View{}, err
	}
	v := pipeline.View{Bead: b, History: h}
	if !withPR {
		return v, nil
	}
	if u := h.PR(); u != "" {
		v.PR, err = r.GH.PR(ctx, u)
	} else {
		v.PR, err = r.GH.FindPR(ctx, "bead/"+b.ID)
	}
	if err != nil || v.PR == nil {
		return v, err
	}
	d.noticePR(r, b, v.PR)
	v.CI = github.Evaluate(v.PR.Checks, r.Cfg.Repo.RequiredChecks)
	if v.PR.State != "OPEN" {
		return v, nil
	}
	base := "origin/" + r.Cfg.Repo.DefaultBranch
	head := v.PR.HeadRefOid
	if !r.Git.Exists(ctx, head) {
		return v, fmt.Errorf("PR head %s is not fetched yet", head)
	}
	if b.Stage() == beads.StageMerge {
		strict := r.rules == nil || r.rules.Strict
		upToDate, err := r.Git.IsAncestor(ctx, base, head)
		if err != nil {
			return v, err
		}
		v.Behind = strict && !upToDate
	}
	v.Approval = pipeline.ReviewApproval(h, v.PR.URL)
	if v.Approval.Reviewed != "" {
		// A reviewed sha that does not exist (typed by hand, wrong) never approves.
		if r.Git.Exists(ctx, v.Approval.Reviewed) {
			ok, err := r.Git.CleanUpdate(ctx, v.Approval.Reviewed, head, base)
			if err != nil {
				return v, err
			}
			v.Approval.Valid = ok
		}
	}
	return v, nil
}

// startRuns starts what Schedule picks, unless the factory is paused.
func (d *Dispatcher) startRuns(ctx context.Context, r *Repo, ctrl *config.Control, cands []pipeline.Candidate, busy map[string]bool) {
	if len(cands) == 0 || d.paused(ctrl) != "" {
		return
	}
	ready, err := r.BD.Ready(ctx, []string{beads.StageImplement, beads.StageChanges, beads.StageReview})
	if err != nil {
		return
	}
	isReady := map[string]bool{}
	for _, b := range ready {
		isReady[b.ID] = true
	}
	var ok []pipeline.Candidate
	for _, c := range cands {
		if isReady[c.Bead.ID] { // dependencies met
			ok = append(ok, c)
		}
	}
	slots := pipeline.Slots{Global: ctrl.Cap - len(d.liveRuns()), Repo: d.Global.RepoCap - len(d.liveIn(r))}
	for _, c := range pipeline.Schedule(ok, busy, slots) {
		h, err := r.BD.History(ctx, c.Bead.ID)
		if err != nil {
			continue
		}
		d.startRun(ctx, r, c.Bead, c.Start, h)
	}
}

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
		if a.Handoff != "" {
			d.dispatcherRecord(ctx, r, v, a.Mode, a.To, a.Handoff, "")
		}
		err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{IfAssignee: beads.Ptr(""), Status: "open", Remove: []string{a.From}, Add: []string{a.To}})
		if err != nil {
			d.logf("%s %s: move %s → %s: %v", r.Name, b.ID, a.From, a.To, err)
			return
		}
		if a.Event != "" {
			ev.Event, ev.Detail = a.Event, a.Detail
			_ = r.Log.Add(ev)
		}
	case pipeline.Escalate:
		d.dispatcherRecord(ctx, r, v, a.Mode, beads.NeedsHuman, a.Handoff, a.Question)
		err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{IfAssignee: beads.Ptr(""), Status: "blocked", Add: []string{beads.NeedsHuman}})
		if err != nil {
			d.logf("%s %s: escalate: %v", r.Name, b.ID, err)
			return
		}
		h, _ := r.BD.History(ctx, b.ID)
		var rec *runrec.Record
		if h != nil {
			rec = h.Latest(nil)
		}
		d.escalated(ctx, r, b, rec)
	case pipeline.PostMerge:
		d.postMerge(ctx, r, v)
	case pipeline.UpdateBranch:
		d.updateBranch(ctx, r, v)
	case pipeline.Merge:
		d.merge(ctx, r, v, a)
	case pipeline.Enqueue:
		if r.Log.Seen(b.ID, "merge.queued", a.Head) {
			return
		}
		method := "merge"
		if p := d.policy(r); len(p.MergeMethods) > 0 {
			method = p.MergeMethods[0]
		}
		if err := r.GH.Merge(ctx, v.PR.Number, method, a.Head); err != nil {
			d.logf("%s %s: merge queue: %v", r.Name, b.ID, err)
			return
		}
		ev.Event, ev.Detail = "merge.queued", a.Head
		_ = r.Log.Add(ev)
	case pipeline.ReadyToMerge:
		ev.Event, ev.Detail = events.ReadyToMerge, a.Head
		if ok, _ := r.Log.Once(ev); ok {
			d.send(ctx, notify.Message{Text: fmt.Sprintf("%s %q\nReady to merge: reviewed, CI green, up to date.\n%s", notify.Tag(r.Name, b.ID), b.Title, v.PR.URL)})
		}
	}
}

// dispatcherRecord writes a dispatcher run record for a move or escalation.
func (d *Dispatcher) dispatcherRecord(ctx context.Context, r *Repo, v pipeline.View, mode, outcome, handoff, question string) {
	now := d.Now()
	w := runrec.Write{Run: newID(runPrefix+"dispatch-", now), Mode: mode, Outcome: outcome,
		Started: now, Ended: now, Handoff: handoff, Question: question}
	if v.PR != nil {
		w.PR, w.Head = v.PR.URL, v.PR.HeadRefOid
	} else if v.History != nil {
		w.PR = v.History.PR()
	}
	if err := r.BD.Comment(ctx, v.Bead.ID, actorDispatcher, w.String()); err != nil {
		d.logf("%s %s: record: %v", r.Name, v.Bead.ID, err)
	}
}

// escalated logs an escalation and sends it to the lead with its options.
func (d *Dispatcher) escalated(ctx context.Context, r *Repo, b *beads.Bead, rec *runrec.Record) {
	q := "The bead needs you (no question was recorded)."
	pr := ""
	if rec != nil {
		pr = rec.PR()
		if rec.Question != "" {
			q = rec.Question
		}
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.Escalated, Detail: oneLine(rec.GetOr("question", ""), 160), Link: pr})
	text := fmt.Sprintf("%s %q\n%s", notify.Tag(r.Name, b.ID), b.Title, q)
	if pr != "" {
		text += "\n" + pr
	}
	text += "\nReply to answer."
	var opts []notify.Option
	for _, l := range optionLetters(q) {
		opts = append(opts, notify.Option{Label: l, Data: answerData(r.Name, b.ID, l)})
	}
	d.send(ctx, notify.Message{Text: text, Options: opts})
}

// optionLetters returns the A), B), ... option letters in a question block.
func optionLetters(q string) []string {
	var out []string
	for _, ln := range strings.Split(q, "\n") {
		t := strings.TrimSpace(ln)
		if len(t) >= 2 && t[1] == ')' && t[0] >= 'A' && t[0] <= 'Z' {
			out = append(out, t[:1])
		}
	}
	return out
}

// noticeNewBeads logs bead.filed for beads created since the log began.
func (d *Dispatcher) noticeNewBeads(ctx context.Context, r *Repo) {
	all, err := r.BD.List(ctx, "", "")
	if err != nil {
		return
	}
	for _, b := range all {
		if b.CreatedAt.After(r.Log.First) {
			_, _ = r.Log.Once(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadFiled, Detail: strings.Join(b.Labels, " ")})
		}
	}
}

// noticePR logs pr.opened and branch.pushed once per PR and head.
func (d *Dispatcher) noticePR(r *Repo, b *beads.Bead, pr *github.PR) {
	_, _ = r.Log.Once(events.Event{Bead: b.ID, Title: b.Title, Event: events.PROpened, Detail: pr.Describe(), Link: pr.URL})
	if pr.State == "OPEN" {
		_, _ = r.Log.Once(events.Event{Bead: b.ID, Title: b.Title, Event: events.BranchPushed, Detail: pr.HeadRefOid, Link: pr.URL})
	}
}
