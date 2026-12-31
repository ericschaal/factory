package dispatch

import (
	"context"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// recordFound records on the bead the beads a found to file, and returns
// the state after it.
func (d *Dispatcher) recordFound(ctx context.Context, r *Repo, v pipeline.View, a pipeline.WithFollowups) (pipeline.State, error) {
	w := d.ownRecord(runrec.ModeFound, v.Bead.Stage())
	w.PR, w.Head, w.Found = v.State.PR, a.Head, a.Beads
	w.Handoff = "CI passed after the rerun of checks the author judged flaky, so the flake is confirmed"
	if v.PR != nil {
		w.PR = v.PR.URL
	}
	return d.step(ctx, r, v.Bead.ID, actorDispatcher, v.State, &w, beads.Update{IfAssignee: beads.Ptr(""), IfStatus: beads.StatusOpen})
}

// fileFound files pending follow-ups and records their delivery in the
// source bead's state. A later tick can recognize an earlier create even if
// the result was lost or the follow-up has since been closed.
func (d *Dispatcher) fileFound(ctx context.Context, r *Repo, v pipeline.View) (pipeline.State, bool) {
	b := v.Bead
	if len(v.State.Found) == 0 {
		return v.State, true
	}
	all, err := r.BD.List(ctx, beads.StatusAll, "")
	if err != nil {
		d.logf("%s %s: list beads to file follow-ups: %v", r.Name, b.ID, err)
		return v.State, false
	}
	known := pipeline.NewFiledFollowups(all)
	var filed []runrec.Bead
	for _, nb := range v.State.Found {
		if !known.Has(b.ID, nb.Title) {
			id, err := r.BD.File(ctx, actorDispatcher, pipeline.FoundSpec(b.ID, nb))
			if err != nil {
				d.logf("%s %s: file %q: %v", r.Name, b.ID, nb.Title, err)
				continue
			}
			d.recordBeadEvent(r, events.Event{Bead: id, Title: nb.Title, Event: events.BeadFiled, Detail: "follow-up of " + b.ID})
			known.Add(b.ID, nb.Title)
		}
		filed = append(filed, nb)
	}
	if len(filed) == 0 {
		return v.State, false
	}
	w := d.ownRecord(runrec.ModeFiled, b.Stage())
	w.PR, w.Found = v.State.PR, filed
	s, err := d.step(ctx, r, b.ID, actorDispatcher, v.State, &w, beads.Update{IfAssignee: beads.Ptr(""), IfStatus: b.Status})
	if err != nil {
		// Filed all the same: the next try finds their delivery markers.
		d.logf("%s %s: record beads filed: %v", r.Name, b.ID, err)
		return v.State, len(filed) == len(v.State.Found)
	}
	return s, len(s.Found) == 0
}
