package dispatch

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// updateBranch brings the head of the merge line up to date with the base
// branch on GitHub (base merged into the PR branch, no force push). The new
// head is a clean update of the reviewed one, so the approval holds and only
// CI runs again. If GitHub cannot merge the base in, the author resolves it.
func (d *Dispatcher) updateBranch(ctx context.Context, r *Repo, v pipeline.View) {
	b := v.Bead
	if err := r.GH.UpdateBranch(ctx, v.PR.Number); err != nil {
		if isConflict(err) {
			base := r.Cfg.Repo.DefaultBranch
			d.act(ctx, r, v, pipeline.Move{From: b.Stage(), To: beads.StageChanges, Mode: runrec.ModeMerge,
				Handoff: pipeline.UpdateHandoff(base), Event: "pr.conflict", Detail: "conflicts with " + base + " → changes"})
			return
		}
		d.logf("%s %s: update branch: %v", r.Name, b.ID, err)
		return
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: "pr.updated",
		Detail: "merged " + r.Cfg.Repo.DefaultBranch + " into the branch; CI reruns, review holds", Link: v.PR.URL})
}

func isConflict(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "conflict")
}

// merge merges the head of the line at the reviewed (or cleanly updated)
// head. A refusal is retried once, whatever GitHub's wording: the first
// refusal at a head is logged and the branch rules are read again (a
// refused method is then replaced); the second refusal at the same head
// goes to the lead. A changed head is a new attempt.
func (d *Dispatcher) merge(ctx context.Context, r *Repo, v pipeline.View, m pipeline.Merge) {
	b := v.Bead
	err := r.GH.Merge(ctx, v.PR.Number, m.Method, m.Head)
	if err != nil {
		ev := events.Event{Bead: b.ID, Title: b.Title, Event: "merge.refused", Detail: m.Head, Link: v.PR.URL}
		if !r.Log.Seen(b.ID, ev.Event, ev.Detail) {
			d.logf("%s %s: GitHub refused the merge (%s); reading the branch rules again and retrying once: %v", r.Name, b.ID, m.Method, err)
			_ = r.Log.Add(ev)
			d.loadRules(ctx, r)
			return
		}
		d.act(ctx, r, v, pipeline.Escalate{Mode: runrec.ModeMerge, Handoff: "merge refused twice: " + oneLine(err.Error(), 300),
			Question: fmt.Sprintf("question: GitHub refused to merge %s twice, after the branch rules were read again (%s). What should happen?\noptions:\n  A) Fix the cause or merge by hand, then answer: the bead goes back to the merge line, or is closed if the PR merged.\n  B) Drop the bead.\npick: A, because the change was reviewed and is green.", v.PR.URL, oneLine(err.Error(), 200))})
		return
	}
	pr, err := r.GH.PR(ctx, strconv.Itoa(v.PR.Number))
	if err != nil {
		return // the next tick sees it merged
	}
	v.PR = pr
	d.postMerge(ctx, r, v)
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
	var followups []runrec.Followup
	if rev := v.History.Latest(func(x *runrec.Record) bool { return x.Skill() == runrec.SkillReview && x.Verdict() == "merge" }); rev != nil {
		followups = rev.Followups
	}
	if ok, _ := r.Log.Once(ev); ok {
		text := fmt.Sprintf("%s %q\nMerged: %s", notify.Tag(r.Name, b.ID), b.Title, pr.URL)
		for _, f := range followups {
			text += "\nFollow-up: " + f.Title
		}
		d.send(ctx, notify.Message{Text: text})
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
			id, err := r.BD.Create(ctx, actorDispatcher, f.Title, f.Type, f.Priority,
				f.Why+"\n\nFollow-up from the review of "+pr.URL+".", []string{"discovered-from:" + b.ID})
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
	reason := "Merged in " + pr.URL
	if sha != "" {
		reason += " as " + sha
	}
	if err := r.BD.Close(ctx, b.ID, actorDispatcher, reason); err != nil {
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
