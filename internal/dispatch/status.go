package dispatch

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
)

// leadItem is one thing that needs the lead, with the one action it needs.
type leadItem struct {
	Bead, Title string
	Action      string // what to do or look at; a goal's Bead is the goal's id, a repo's its name
	Detail      string
	Link        string
}

// renderNeedsYou is the section that opens Status.
func renderNeedsYou(items []leadItem) string {
	if len(items) == 0 {
		return "Nothing needs you\n"
	}
	actionW, beadW := 0, 0
	for _, it := range items {
		actionW = max(actionW, len(it.Action))
		beadW = max(beadW, len(it.Bead))
	}
	var b strings.Builder
	b.WriteString("Needs you\n")
	for _, it := range items {
		fmt.Fprintf(&b, "  %-*s %-*s %q", actionW, it.Action, beadW, it.Bead, it.Title)
		if it.Detail != "" {
			fmt.Fprintf(&b, ": %s", it.Detail)
		}
		if it.Link != "" {
			fmt.Fprintf(&b, "  %s", it.Link)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// uncheckedMerge is the item for a bead whose PR may be ready to merge by
// hand, which err kept status from finding out. pr is its URL, if known.
func uncheckedMerge(b *beads.Bead, pr string, err error) leadItem {
	return leadItem{Bead: b.ID, Title: b.Title, Action: "not checked",
		Detail: "could not check whether it is ready to merge: " + pipeline.OneLine(err.Error(), 160), Link: pr}
}

// uncheckedRepo is the item for what repo name may have waiting on the lead,
// its beads or its goals, which err kept status from finding out.
func uncheckedRepo(name, what string, err error) leadItem {
	return leadItem{Bead: name, Title: what, Action: "not checked",
		Detail: "could not check whether any need you: " + pipeline.OneLine(err.Error(), 160)}
}

// needsYou lists what waits on the lead in one repo: what pipeline.NeedOf
// says of each bead, with the PRs to merge by hand after the rest.
func (r *Repo) needsYou(ctx context.Context, all []beads.Bead, autoMerge bool, now time.Time) []leadItem {
	var items []leadItem
	var merge []pipeline.View
	var unread []string
	for i := range all {
		b := &all[i]
		dropFailed := b.Has(beads.DropRequested) && r.Log.SeenEvent(b.ID, events.DropFailed)
		switch pipeline.NeedOf(b, dropFailed, autoMerge) {
		case pipeline.NeedDropFailed:
			items = append(items, leadItem{Bead: b.ID, Title: b.Title, Action: "drop failed",
				Detail: "the factory tries again each tick; look at why (factory logs)"})
		case pipeline.NeedAnswer:
			it := leadItem{Bead: b.ID, Title: b.Title, Action: "answer"}
			if s, err := r.state(ctx, b); err != nil {
				it.Detail = fmt.Sprintf("could not read the question: %s. To start it over: bd update %s --unset-metadata %s"+
					`, then factory answer %s "<what to do>", or drop it: factory drop %s`,
					pipeline.OneLine(err.Error(), 160), b.ID, beads.MetaKey, b.ID, b.ID)
			} else {
				it.Link = s.PR
				if s.Question != nil {
					it.Detail = pipeline.OneLine(s.Question.Proposal, 160)
				}
			}
			items = append(items, it)
		case pipeline.NeedMergeLook:
			v, err := r.observe(ctx, b, true)
			switch {
			case err != nil:
				pr := v.State.PR
				if v.PR != nil {
					pr = v.PR.URL
				}
				unread = append(unread, b.ID)
				items = append(items, uncheckedMerge(b, pr, err))
			case v.PR != nil:
				merge = append(merge, v)
			}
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
				items = append(items, uncheckedMerge(v.Bead, v.PR.URL, err))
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
			items = append(items, leadItem{Bead: v.Bead.ID, Title: v.Bead.Title,
				Action: fmt.Sprintf("merge #%d", v.PR.Number), Link: v.PR.URL})
		}
	}
	return items
}

// Status opens with what needs the lead, then describes live runs and the
// merge line. It reads beads, GitHub and the control state, so the CLI and the
// bot share it, each with its clock's now. The caller loads each repo's
// branch rules first (LoadRules).
func Status(ctx context.Context, g *config.Global, ctrl config.ControlFile, repos []*Repo, now time.Time) string {
	var items []leadItem
	var rest strings.Builder
	for _, r := range repos {
		fmt.Fprintf(&rest, "\n%s\n", r.Name)
		its, err := r.status(ctx, &rest, g, now)
		if err != nil {
			fmt.Fprintf(&rest, "  bd unavailable: %v\n", err)
			items = append(items, uncheckedRepo(r.Name, "beads", err))
			continue
		}
		items = append(items, its...)
	}
	out := statusHeader(g, ctrl, now) + "\n" + renderNeedsYou(items) + rest.String()
	return strings.TrimSpace(out)
}

// statusHeader is the line on the factory itself.
func statusHeader(g *config.Global, ctrl config.ControlFile, now time.Time) string {
	c, err := ctrl.Load()
	if err != nil {
		return fmt.Sprintf("factory: control state unreadable, new runs held (%v)\n", err)
	}
	state := "running"
	switch {
	case !Running():
		state = "stopped (no factory run)"
	case c.Paused:
		state = "paused"
	}
	var limits []string
	for s, l := range pipeline.InForce(c.Limits, now) {
		limits = append(limits, s+" usage limit until "+l.Until.Local().Format("Mon 15:04"))
	}
	slices.Sort(limits)
	if len(limits) > 0 {
		state += "; " + strings.Join(limits, ", ")
	}
	return fmt.Sprintf("factory: %s, cap %d, auto-merge %v\n", state, g.Cap, g.AutoMerge)
}

// status writes the repo's beads in the pipeline to w and returns what
// needs the lead there. On an error, bd could not list the beads and nothing
// was written.
func (r *Repo) status(ctx context.Context, w *strings.Builder, g *config.Global, now time.Time) ([]leadItem, error) {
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
		items = append(items, uncheckedRepo(r.Name, "goals", err))
	}
	for _, g := range idle {
		items = append(items, leadItem{Bead: g.ID, Title: g.Goal, Action: "goal done?",
			Detail: fmt.Sprintf("its work has all closed, none for a week; factory goal done %s, or factory goal not-yet %s", g.ID, g.ID)})
	}
	prs := make(map[string]string, len(all))
	for i := range all {
		if s, err := r.state(ctx, &all[i]); err == nil && s.PR != "" {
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
	renderStatus(w, pipeline.Status(all, prs, isReady, holders, g.PathScheduling), holders)
	return items, nil
}

// renderStatus writes one repo's listed beads, then the counts of the rest.
func renderStatus(w *strings.Builder, st pipeline.RepoStatus, holders map[string]string) {
	for _, row := range st.Listed {
		fmt.Fprintf(w, "  %-8s %-9s %-14s %q", strings.TrimPrefix(row.Stage, "stage:"), row.Word, row.ID, row.Title)
		if row.PR != "" {
			fmt.Fprintf(w, "  %s", row.PR)
		}
		w.WriteString("\n")
	}
	if st.Slot > 0 {
		fmt.Fprintf(w, "  %d more bead(s) waiting for an agent slot\n", st.Slot)
	}
	if st.Dep > 0 {
		fmt.Fprintf(w, "  %d bead(s) waiting on a dependency\n", st.Dep)
	}
	for _, a := range slices.Sorted(maps.Keys(st.Work)) {
		fmt.Fprintf(w, "  %d bead(s) waiting on %s, held by %s\n", st.Work[a], a, holders[a])
	}
	if st.ToApprove > 0 {
		fmt.Fprintf(w, "  %d bead(s) ready in the Backlog name a risk and wait for you to approve them (factory approve <id>)\n", st.ToApprove)
	}
	if st.Unplanned > 0 {
		fmt.Fprintf(w, "  %d bead(s) with no stage, waiting for planning\n", st.Unplanned)
	}
}
