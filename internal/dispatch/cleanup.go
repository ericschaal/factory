package dispatch

import (
	"context"
	"errors"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// closeDoneEpics closes each epic in open whose children are all closed now
// (pipeline.EpicDone), merged or dropped, this tick or earlier. It runs after
// the merges, so an epic closes in the tick its last child merges; one whose
// close failed is tried again next tick.
func (d *Dispatcher) closeDoneEpics(ctx context.Context, r *Repo, open []beads.Bead) {
	for i := range open {
		e := &open[i]
		if e.Type != "epic" {
			continue
		}
		kids, err := r.BD.Children(ctx, e.ID)
		if err != nil {
			d.logf("%s %s: epic children: %v", r.Name, e.ID, err)
			continue
		}
		if !pipeline.EpicDone(e, kids) {
			continue
		}
		if err := d.closeBead(ctx, r, e.ID, actorDispatcher, pipeline.EpicReason); err != nil {
			d.logf("%s %s: close epic: %v", r.Name, e.ID, err)
			continue
		}
		d.recordBeadEvent(r, events.Event{Bead: e.ID, Title: e.Title, Event: events.BeadClosed, Detail: "epic complete"})
	}
}

// closeOutWaiting closes out a blocked bead, waiting on the lead or held by
// them after Take it over, whose PR was merged or closed on GitHub meanwhile,
// as pipeline.WaitingPR decides.
func (d *Dispatcher) closeOutWaiting(ctx context.Context, r *Repo, blocked []beads.Bead) {
	for i := range blocked {
		b := &blocked[i]
		if s := b.Stage(); s == "" || s == beads.StageImplement {
			continue
		}
		s, err := r.state(ctx, b)
		if err != nil {
			d.logf("%s %s: waiting PR state: %v", r.Name, b.ID, err)
			continue
		}
		if s.PR == "" {
			continue
		}
		pr, err := r.GH.PR(ctx, s.PR)
		if err != nil {
			d.logf("%s %s: read waiting PR %s: %v", r.Name, b.ID, s.PR, err)
			continue
		}
		if a := pipeline.WaitingPR(pr); a != nil {
			d.act(ctx, r, pipeline.View{Bead: b, State: s, PR: pr}, a)
		}
	}
}

// cleanLeftovers removes the workspace of each closed bead that still has
// one (pipeline.LeftoverWorkspaces), and the branches of each closed bead
// whose local bead/<id> branch is still there (pipeline.LeftoverBranches):
// the cleanup on drop or merge failed. listed are the beads this tick listed
// as not closed; any other bead with a workspace or branch is looked up. One
// that fails again is logged and tried next tick.
func (d *Dispatcher) cleanLeftovers(ctx context.Context, r *Repo, listed []beads.Bead) {
	branches, err := r.Git.BeadBranches(ctx)
	if err != nil {
		d.logf("%s: list bead branches: %v", r.Name, err)
		return
	}
	status := map[string]string{}
	for _, b := range listed {
		status[b.ID] = b.Status
	}
	lookUp := func(id string) {
		if _, ok := status[id]; ok {
			return
		}
		if b, err := r.BD.Show(ctx, id); err == nil {
			status[id] = b.Status
		} else if !errors.Is(err, beads.ErrNotFound) {
			d.logf("%s %s: lookup for cleanup: %v", r.Name, id, err)
		}
	}
	for _, br := range branches {
		if id, ok := strings.CutPrefix(br, "bead/"); ok {
			lookUp(id)
		}
	}
	for _, id := range pipeline.LeftoverBranches(branches, status) {
		d.removeLeftover(ctx, r, id, "bead/"+id)
	}
	for _, id := range d.leftoverWorkspaces(ctx, r, status, lookUp) {
		if err := d.removeBeadWorkspace(ctx, r, id); err != nil {
			d.logf("%s %s: cleanup of a closed bead's workspace, trying again next tick: %v", r.Name, id, err)
			continue
		}
		d.logf("%s %s: removed the closed bead's workspace", r.Name, id)
	}
}

// removeLeftover removes a closed bead's workspace and branches, logging a
// failure for the next tick to retry.
func (d *Dispatcher) removeLeftover(ctx context.Context, r *Repo, id, branch string) {
	if err := d.removeBead(ctx, r, id, branch); err != nil {
		d.logf("%s %s: cleanup of a closed bead, trying again next tick: %v", r.Name, id, err)
		return
	}
	d.logf("%s %s: removed the closed bead's workspace and branch %s", r.Name, id, branch)
}
