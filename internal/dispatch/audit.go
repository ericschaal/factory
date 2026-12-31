package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// The code audit: a headless audit run that reads what merged on a repo's
// default branch since the last commit it audited, and files at most
// pipeline.AuditMax proposals in the repo's backlog. It is a planning round,
// so it never runs beside refinement or a replan in the same repo. Its
// event-log entries are its only record: audit.started, and audit.ended
// with the commit it read or why it failed.

// maybeAudit starts an audit when one is due (pipeline.AuditDue), after
// the tick's starts and refinement, so it takes a slot only nothing else
// wanted.
func (d *Dispatcher) maybeAudit(ctx context.Context, r *Repo, ctrl *config.Control, fetched bool) {
	model, limited := d.pickModel(ctrl, r.Config().Models.Audit, d.lastStartsOf(events.AuditStarted))
	n := pipeline.AuditNow{
		Fetched:  fetched,
		Paused:   ctrl.Paused || limited,
		FreeSlot: d.hasFreeSlot(r),
		Planning: d.planningCount(r) > 0,
		Forced:   slices.Contains(ctrl.Audit, controlKey(r)),
		Now:      d.Now(),
	}
	// The event log is read only when nothing else rules the audit out.
	if !n.Possible() {
		return
	}
	evs, err := r.Log.Read()
	if err != nil {
		d.logf("%s: audit: %v", r.Name, err)
		return
	}
	n.Last = pipeline.ReadLastAudit(evs)
	if !n.ShouldList() {
		return
	}
	own, err := listSource(ctx, r.BD, beadtype.Audit, pipeline.AuditLabel)
	if err != nil {
		d.logf("%s: audit: bd list: %v", r.Name, err)
		return
	}
	if !pipeline.AuditDue(n, own) {
		return
	}
	head, err := r.Git.Head(ctx, "origin/"+r.Branch())
	if err != nil {
		d.logf("%s: audit: %v", r.Name, err)
		return
	}
	// The request is used once: the next audit waits for its merges again.
	// It does not start until the request is cleared, so a control file it
	// cannot write does not spend a run every tick.
	if n.Forced {
		if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) {
			c.Audit = slices.DeleteFunc(c.Audit, func(s string) bool { return s == controlKey(r) })
		}); err != nil {
			d.logf("%s: audit: clearing the request: %v", r.Name, err)
			return
		}
	}
	id := newID(runrec.RunPrefix+"audit-", d.Now())
	if err := r.Log.Add(events.Event{Event: events.AuditStarted, Run: id, Link: logPath(r, id), Model: model, Time: n.Now}); err != nil {
		d.logf("%s: record audit start: %v", r.Name, err)
		if n.Forced {
			d.restoreAuditRequest(ctx, r)
		}
		return
	}
	clock := d.Now
	d.startPlanning(ctx, r, func(ctx context.Context) {
		res, err := d.audit(ctx, r, id, model, n.Last, head, own)
		detail := head
		if err != nil {
			detail = pipeline.AuditFailedDetail(pipeline.OneLine(err.Error(), 400))
			d.logf("%s: audit %s: %v", r.Name, id, err)
		}
		ev := events.Event{Event: events.AuditEnded, Run: id, Detail: detail, Time: clock()}
		ev.Measure(model, res)
		if err := r.Log.Add(ev); err != nil {
			d.logf("%s: record audit end %s: %v", r.Name, id, err)
		}
		var limit *agentrun.LimitError
		if errors.As(res.Err, &limit) {
			d.pauseForLimit(model, limit)
		}
	})
}

// audit runs the audit on head in a fresh planning workspace and files what
// it proposes. It returns the run's last result, and an error when it
// filed nothing it was meant to.
func (d *Dispatcher) audit(ctx context.Context, r *Repo, id, model string, last pipeline.LastAudit, head string, own []beads.Bead) (agentrun.Result, error) {
	ws, err := d.preparePlanningWS(ctx, r)
	if err != nil {
		return agentrun.Result{}, err
	}
	defer d.removePlanningWS(ctx, r, ws)
	if err := writeRunFiles(r, id, map[string]string{"brief.md": auditBrief(r, last, head, own)}); err != nil {
		return agentrun.Result{}, err
	}
	spec := agent.Spec{Dir: d.Workspace.RepoDir(ws), Skill: "audit", Prompt: d.Workspace.InputPath(ws, briefPath(r, id)),
		JSONSchema: pipeline.AuditSchema, PluginDir: r.PluginDir, LogPath: logPath(r, id), PIDPath: pidPath(r, id)}
	if err := d.prepareSpec(ctx, r, id, ws, model, &spec, []string{"brief.md"}); err != nil {
		return agentrun.Result{}, err
	}
	var problem string
	res, end, err := d.planningTurns(ctx, model, spec, func(raw []byte, _ string) (bool, error) {
		reportProblem(d.logf, r, events.Event{Run: id, Link: logPath(r, id)}, raw, &problem)
		specs, dropped, err := pipeline.PlanAudit(raw, last.Commit, head)
		if err != nil {
			return false, err
		}
		for _, why := range dropped {
			d.logf("%s: audit %s: dropped %s", r.Name, id, why)
		}
		return true, d.fileAudit(ctx, r, specs)
	})
	switch end {
	case pipeline.PlanningApplied:
		return res, nil
	case pipeline.PlanningLimit:
		return res, res.Err
	case pipeline.PlanningKilled:
		return res, errors.New("it ran past the timeout, or the dispatcher stopped")
	case pipeline.PlanningStartErr:
		return res, fmt.Errorf("could not start: %w", err)
	}
	return res, err
}

// fileAudit files the proposals, until one fails.
func (d *Dispatcher) fileAudit(ctx context.Context, r *Repo, specs []beads.Spec) error {
	for _, s := range specs {
		bid, err := r.BD.File(ctx, pipeline.ActorAudit, s)
		if err != nil {
			return fmt.Errorf("bead %q: %w", s.Title, err)
		}
		d.recordBeadEvent(r, events.Event{Bead: bid, Title: s.Title, Event: events.BeadFiled, Detail: "audit"})
	}
	return nil
}

// auditBrief is the audit's brief: the range to read and what it filed
// before, so it does not propose the same again.
func auditBrief(r *Repo, last pipeline.LastAudit, head string, own []beads.Bead) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Audit %s\n\n", r.Name)
	if last.Commit != "" {
		fmt.Fprintf(&b, "Read what merged on %s from %s to %s: `git log --first-parent %s..%s`.\n",
			r.Branch(), last.Commit, head, last.Commit, head)
	} else {
		fmt.Fprintf(&b, "This is the first audit. Read the last %d merges on %s, up to %s: `git log --first-parent -%d %s`.\n",
			pipeline.AuditMerges, r.Branch(), head, pipeline.AuditMerges, head)
	}
	fmt.Fprintf(&b, "\nReturn at most %d findings.\n", pipeline.AuditMax)
	if len(own) > 0 {
		b.WriteString("\n## Proposals filed before\n\nDo not propose these again unless the code shows they came back.\n\n")
		for _, o := range own {
			fmt.Fprintf(&b, "- %s (%s): %s\n", o.ID, o.Status, o.Title)
		}
	}
	return b.String()
}

func (d *Dispatcher) restoreAuditRequest(ctx context.Context, r *Repo) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) { addAuditRequest(c, r) }); err != nil {
		d.logf("%s: restore the forced audit request: %v; ask again with factory audit", r.Name, err)
	}
}

func addAuditRequest(c *config.Control, r *Repo) {
	key := controlKey(r)
	if !slices.Contains(c.Audit, key) {
		c.Audit = append(c.Audit, key)
	}
}

// RequestAudit asks the dispatcher for a code audit in r without waiting
// for pipeline.AuditMerges merges. It still waits for the audit's open
// beads, and the message says how many there are.
func RequestAudit(ctx context.Context, ctrl config.ControlFile, r *Repo) (string, error) {
	own, err := listSource(ctx, r.BD, beadtype.Audit, pipeline.AuditLabel)
	if err != nil {
		return "", err
	}
	if _, err := ctrl.Update(func(c *config.Control) { addAuditRequest(c, r) }); err != nil {
		return "", err
	}
	if open := pipeline.AuditOpen(own); open > 0 {
		return fmt.Sprintf("Audit queued for %s: it waits until the %d bead(s) the last audit filed are closed or set aside, then starts at the next eligible tick.", r.Name, open), nil
	}
	return "Audit queued for " + r.Name + ": it starts at the next eligible tick.", nil
}
