package dispatch

import (
	"context"
	"errors"
	"strings"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/pipeline"
)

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

// leftoverWorkspaces is pipeline.LeftoverWorkspaces of the repo's bead
// workspaces. lookUp reads a bead's status into status.
func (d *Dispatcher) leftoverWorkspaces(ctx context.Context, r *Repo, status map[string]string, lookUp func(string)) []string {
	prefix := wsPrefix(r) + pipeline.WorkspaceBead
	ids, err := d.jobWorkspace(r).List(ctx, prefix)
	if err != nil {
		d.logf("%s: list workspaces: %v", r.Name, err)
		return nil
	}
	_, old, err := d.previousWorkspace(ctx, r, prefix)
	if err != nil {
		d.logf("%s: list previous workspaces: %v", r.Name, err)
		return nil
	}
	ids = append(ids, old...)
	var beadsWith []string
	for _, id := range ids {
		b := strings.TrimPrefix(id, prefix)
		lookUp(b)
		beadsWith = append(beadsWith, b)
	}
	return pipeline.LeftoverWorkspaces(beadsWith, status)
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
