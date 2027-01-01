package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
)

// needsYou lists what waits on the lead in one repo: what pipeline.NeedOf
// says of each bead, with the PRs to merge by hand after the rest.
func (r *Repo) needsYou(ctx context.Context, all []beads.Bead, autoMerge bool, now time.Time) []pipeline.LeadItem {
	var items []pipeline.LeadItem
	var merge []pipeline.View
	var unread []string
	for i := range all {
		b := &all[i]
		dropFailed := b.Has(beads.DropRequested) && r.Log.SeenEvent(b.ID, events.DropFailed)
		if it, ok := pipeline.BeadLeadItem(b, dropFailed, autoMerge); ok {
			items = append(items, it)
			continue
		}
		if pipeline.NeedOf(b, dropFailed, autoMerge) != pipeline.NeedMergeLook {
			continue
		}
		v, err := r.observe(ctx, b, true)
		switch {
		case err != nil:
			unread = append(unread, b.ID)
			items = append(items, pipeline.UncheckedMergeLeadItem(b, v, err))
		case v.PR != nil:
			merge = append(merge, v)
		}
	}
	if len(merge) == 0 {
		return items
	}
	mainCI, _, age, err := r.mainChecks(ctx, now)
	if err != nil {
		err = fmt.Errorf("checks on %s: %w", r.Branch(), err)
		for _, v := range merge {
			if v.PR.State == github.PROpen {
				items = append(items, pipeline.UncheckedMergeLeadItem(v.Bead, v, err))
			}
		}
		return items
	}
	for i := range merge {
		merge[i].Main, merge[i].MainAge = mainCI, age
	}
	acts := pipeline.MergeLine(merge, unread, r.policy(autoMerge), now)
	for _, v := range merge {
		if _, ok := pipeline.Final(acts[v.Bead.ID]).(pipeline.ReadyToMerge); ok {
			items = append(items, pipeline.MergeLeadItem(v.Bead, v.PR))
		}
	}
	return items
}

// Status opens with what needs the lead, then describes live runs and the
// merge line. It reads beads, GitHub and the control state, so the CLI and the
// bot share it, each with its clock's now. The caller loads each repo's
// branch rules first (LoadRules).
func Status(ctx context.Context, g *config.Global, ctrl config.ControlFile, repos []*Repo, now time.Time) string {
	var items []pipeline.LeadItem
	var rest strings.Builder
	for _, r := range repos {
		fmt.Fprintf(&rest, "\n%s\n", r.Name)
		its, err := r.status(ctx, &rest, g, now)
		if err != nil {
			fmt.Fprintf(&rest, "  bd unavailable: %v\n", err)
			items = append(items, pipeline.UncheckedBeadsLeadItem(r.Name, err))
			continue
		}
		items = append(items, its...)
	}
	c, ctrlErr := ctrl.Load()
	out := pipeline.StatusHeader(Running(), c, ctrlErr, g.Cap, g.AutoMerge, now) + "\n" + pipeline.RenderNeedsYou(items) + rest.String()
	return strings.TrimSpace(out)
}

// status writes the repo's beads in the pipeline to w and returns what
// needs the lead there. On an error, bd could not list the beads and nothing
// was written.
func (r *Repo) status(ctx context.Context, w *strings.Builder, g *config.Global, now time.Time) ([]pipeline.LeadItem, error) {
	all, err := r.BD.List(ctx, "open,in_progress,blocked", "")
	if err != nil {
		return nil, err
	}
	// Include the reservations of runs claimed since the last tick.
	holders := pipeline.WorkHolders(all)
	// The tick drops deferred beads too, so they show while dropping.
	deferred, err := r.BD.List(ctx, beads.StatusDeferred, beads.DropRequested)
	if err != nil {
		return nil, err
	}
	all = append(all, deferred...)
	items := r.needsYou(ctx, all, g.AutoMerge, now)
	idle, err := IdleGoals(ctx, r, now)
	if err != nil {
		items = append(items, pipeline.UncheckedGoalsLeadItem(r.Name, err))
	}
	for _, g := range idle {
		items = append(items, pipeline.IdleGoalLeadItem(g))
	}
	prs := make(map[string]string, len(all))
	for i := range all {
		if s, _, err := pipeline.LoadState(&all[i]); err == nil && s.PR != "" {
			prs[all[i].ID] = s.PR
		}
	}
	// Only the beads bd ready returns can start (startRuns); the rest of the
	// queue waits on an open blocker. If the query fails, isReady is nil.
	var isReady map[string]bool
	if ready, err := r.BD.Ready(ctx, []string{beads.StageImplement, beads.StageChanges, beads.StageReview}); err != nil {
		fmt.Fprintf(w, "  could not check dependencies, so counts for agent slots or paths may include beads blocked by dependencies: %s\n",
			pipeline.OneLine(err.Error(), 160))
	} else {
		isReady = make(map[string]bool, len(ready))
		for _, x := range ready {
			isReady[x.ID] = true
		}
	}
	w.WriteString(pipeline.RenderStatus(pipeline.Status(all, prs, isReady, holders, g.PathScheduling), holders))
	return items, nil
}
