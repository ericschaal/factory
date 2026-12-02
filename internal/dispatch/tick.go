package dispatch

import (
	"context"
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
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

	// Busy areas: a live run's, and those with a PR in flight, including
	// beads waiting on the lead or held by hand.
	held, err := r.BD.List(ctx, "in_progress,blocked", "")
	if err != nil {
		d.logf("%s: bd list: %v", r.Name, err)
		return
	}
	busy := pipeline.BusyAreas(append(held, open...))
	for _, lr := range d.liveIn(r) {
		if a := lr.bead.Area(); a != "" {
			busy[a] = true
		}
	}
	p := d.policy(r)
	mainCI := d.observeMain(ctx, r)
	var cands []pipeline.Candidate
	var merge []pipeline.View
	for i := range open {
		b := &open[i]
		stage := b.Stage()
		if !inPipeline(stage) || b.Has(beads.NeedsHuman) {
			continue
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
		v.Main = mainCI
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

// observeMain reads the checks at the default branch's head, one GitHub call
// per repo per tick, and tells the lead once per red head, when nothing is
// still running there. A failed read leaves State empty: PRs red on any
// check then wait for the next tick.
func (d *Dispatcher) observeMain(ctx context.Context, r *Repo) github.CI {
	ci, sha, err := r.mainChecks(ctx)
	if err != nil {
		d.logf("%s: checks on %s: %v", r.Name, r.Cfg.Repo.DefaultBranch, err)
		return ci
	}
	red := pipeline.MainRed(ci)
	if ci.State != "fail" || len(red) == 0 {
		return ci
	}
	var names []string
	for _, c := range red {
		names = append(names, c.Label())
	}
	branch := r.Cfg.Repo.DefaultBranch
	if ok, _ := r.Log.Once(events.Event{Event: events.MainRed, Detail: sha}); ok {
		d.send(ctx, notify.Message{Text: fmt.Sprintf("[%s] %s is red at %s: %s.\nPRs whose failed checks fail on %s too wait for it instead of going to their authors. The merge line keeps running, so a fix can merge.",
			r.Name, branch, sha[:min(12, len(sha))], strings.Join(names, ", "), branch)})
	}
	return ci
}

// mainChecks reads and judges the checks at the default branch's head.
func (r *Repo) mainChecks(ctx context.Context) (github.CI, string, error) {
	c, err := r.GH.Checks(ctx, r.Cfg.Repo.DefaultBranch)
	if err != nil {
		return github.CI{}, "", err
	}
	return github.Evaluate(c.Checks, r.Cfg.Repo.RequiredChecks), c.Oid, nil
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
		h, err := r.history(ctx, b)
		s := pipeline.Fold(h)
		if err != nil || s.PR == "" {
			continue
		}
		pr, err := r.GH.PR(ctx, s.PR)
		if err != nil || pr.State != "MERGED" {
			continue
		}
		d.postMerge(ctx, r, pipeline.View{Bead: b, State: s, PR: pr})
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
	v, err := r.observe(ctx, b, withPR)
	if v.PR != nil {
		d.noticePR(r, b, v.PR)
	}
	return v, err
}

func (r *Repo) observe(ctx context.Context, b *beads.Bead, withPR bool) (pipeline.View, error) {
	h, err := r.history(ctx, b)
	if err != nil {
		return pipeline.View{}, err
	}
	v := pipeline.View{Bead: b, State: pipeline.Fold(h)}
	if !withPR {
		return v, nil
	}
	v.PR, err = r.findPR(ctx, b, v.State.PR)
	if err != nil || v.PR == nil {
		return v, err
	}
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
	v.Approval = pipeline.ReviewApproval(v.State, v.PR.URL)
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

// findPR is the bead's PR: url, the latest record's, else the open PR of its
// bead/<id> branch. nil when it has none.
func (r *Repo) findPR(ctx context.Context, b *beads.Bead, url string) (*github.PR, error) {
	if u := url; u != "" {
		return r.GH.PR(ctx, u)
	}
	return r.GH.FindPR(ctx, "bead/"+b.ID)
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
			d.dispatcherRecord(ctx, r, v, a.Mode, a.To, a.Handoff, nil)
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
	case pipeline.Drop:
		if err := d.dropBead(ctx, r, b, v.PR, actorDispatcher, a.Reason); err != nil {
			d.logf("%s %s: drop: %v", r.Name, b.ID, err)
		}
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
	case pipeline.Rerun:
		d.rerun(ctx, r, v, a)
	case pipeline.WithFollowups:
		if d.fileBeads(ctx, r, a.Beads) {
			d.act(ctx, r, v, a.Then)
		}
	case pipeline.ReadyToMerge:
		ev.Event, ev.Detail = events.ReadyToMerge, a.Head
		if ok, _ := r.Log.Once(ev); ok {
			d.send(ctx, notify.Message{Text: fmt.Sprintf("%s %q\nReady to merge: reviewed, CI green, up to date.\n%s", notify.Tag(r.Name, b.ID), b.Title, v.PR.URL)})
		}
	}
}

// dispatcherRecord writes a dispatcher run record for a move or escalation.
func (d *Dispatcher) dispatcherRecord(ctx context.Context, r *Repo, v pipeline.View, mode, outcome, handoff string, question *contract.Question) {
	now := d.Now()
	w := runrec.Write{Run: newID(runPrefix+"dispatch-", now), Mode: mode, Outcome: outcome,
		Started: now, Ended: now, Handoff: handoff, Question: question}
	if v.PR != nil {
		w.PR, w.Head = v.PR.URL, v.PR.HeadRefOid
	} else {
		w.PR = v.State.PR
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
		pr = rec.PR
		if rec.Question != nil {
			q = rec.Question.Text()
		}
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.Escalated, Detail: oneLine(rec.Ask(), 160), Link: pr})
	text := fmt.Sprintf("%s %q\n%s", notify.Tag(r.Name, b.ID), b.Title, q)
	if pr != "" {
		text += "\n" + pr
	}
	text += "\nReply to answer."
	var opts []notify.Option
	for _, l := range optionLetters(q) {
		opts = append(opts, notify.Option{Label: l, Data: answerData(r.Name, b.ID, l)})
	}
	opts = append(opts, notify.Option{Label: "Drop", Data: answerData(r.Name, b.ID, "drop")})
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

// rerun reruns the failed jobs of each workflow run behind the failed
// checks, then records it: the record is what counts reruns per head.
func (d *Dispatcher) rerun(ctx context.Context, r *Repo, v pipeline.View, a pipeline.Rerun) {
	b := v.Bead
	done := map[int64]bool{}
	for _, c := range a.Checks {
		id := c.RunID()
		if id == 0 || done[id] {
			continue
		}
		if err := r.GH.RerunFailed(ctx, id); err != nil {
			// Usually the run has jobs still going; the next tick tries again.
			d.logf("%s %s: rerun %d: %v", r.Name, b.ID, id, err)
			return
		}
		done[id] = true
	}
	names := make([]string, 0, len(a.Checks))
	for _, c := range a.Checks {
		names = append(names, c.Label())
	}
	why := "the jobs were cancelled or timed out, not failed by the code"
	if a.Kind == pipeline.RerunFlaky {
		why = "the author judged the failure flaky and unrelated to the change"
	}
	now := d.Now()
	w := runrec.Write{Run: newID(runPrefix+"dispatch-", now), Mode: runrec.ModeRerun, Outcome: b.Stage(),
		PR: v.PR.URL, Head: a.Head, Started: now, Ended: now,
		Handoff: "reran " + strings.Join(names, ", ") + ": " + why,
		Rerun:   pipeline.RerunFacts(a)}
	if err := r.BD.Comment(ctx, b.ID, actorDispatcher, w.String()); err != nil {
		d.logf("%s %s: rerun record: %v", r.Name, b.ID, err)
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: "ci.rerun", Detail: a.Kind + ": " + strings.Join(names, ", "), Link: v.PR.URL})
}

// fileBeads files the beads not already open under the same title. It
// reports whether every bead is filed, so the action after it runs once they are.
func (d *Dispatcher) fileBeads(ctx context.Context, r *Repo, bs []pipeline.NewBead) bool {
	open, err := r.BD.List(ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		return false
	}
	have := map[string]bool{}
	for _, x := range open {
		have[x.Title] = true
	}
	for _, nb := range bs {
		if have[nb.Title] {
			continue
		}
		var deps []string
		if nb.DiscoveredFrom != "" {
			deps = []string{"discovered-from:" + nb.DiscoveredFrom}
		}
		id, err := r.BD.Create(ctx, actorDispatcher, nb.Title, nb.Type, nb.Priority, nb.Description, deps)
		if err != nil {
			d.logf("%s: file %q: %v", r.Name, nb.Title, err)
			return false
		}
		_ = r.Log.Add(events.Event{Bead: id, Title: nb.Title, Event: events.BeadFiled, Detail: "from " + nb.DiscoveredFrom})
		d.send(ctx, notify.Message{Text: fmt.Sprintf("%s %q\nFiled: a check the author judged flaky passed on rerun.", notify.Tag(r.Name, id), nb.Title)})
	}
	return true
}
